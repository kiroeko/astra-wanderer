package netcode

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

type Admission struct {
	Principal  string
	ActorData  []byte // Trusted, encoded initial actor data for this World.
	Checkpoint *ActorCheckpoint
	Reconnect  ReconnectRetention
	// HideMembership excludes this seat from the other members' roster.
	HideMembership bool
}

// Authorizer verifies a fresh ticket and resolves the seat's identity and
// initial actor data. It runs in the network loop and should complete without I/O.
// A reconnect uses the credential issued to the already authorized seat.
type Authorizer func(room string, ticket []byte) (Admission, error)

type ServerConfig struct {
	PollInterval       time.Duration
	JoinTimeout        time.Duration
	MaxRooms           int
	MaxConnections     int
	MaxMessagesPerPoll int
	ReceiveQuota       ReceiveQuotaConfig
	SendBudget         SendBudgetConfig
	SplitReliableLanes bool
	Authorize          Authorizer
	// ActionTrace records diagnostics until the host stops its room and network loops.
	ActionTrace *ActionTrace
	// RequireReservations accepts fresh joins only with tickets issued by the owning Room.
	RequireReservations bool
}

func DefaultServerConfig(authorize Authorizer) ServerConfig {
	return ServerConfig{
		PollInterval: 2 * time.Millisecond, JoinTimeout: 5 * time.Second,
		MaxRooms: 64, MaxConnections: 1024, MaxMessagesPerPoll: 256, Authorize: authorize,
		ReceiveQuota: ReceiveQuotaConfig{
			MessagesPerSecond: 1024, BytesPerSecond: 1 << 20, BurstMessages: 256, BurstBytes: 128 << 10,
		},
	}
}

type Server struct {
	transport Transport
	lanes     LaneTransport
	config    ServerConfig
	rooms     map[string]*Room
	peers     map[Connection]*peer
	peerCount atomic.Int32
	// The random room epoch spreads tick writers across fixed, host-lifetime counters.
	tickDurations [16]tickDurationShard
	receiveQuota  receiveQuotaCounters
	sendMetrics   sendCounters

	mu       sync.RWMutex
	started  bool
	stopping bool
	runCtx   context.Context
	cancel   context.CancelFunc
	workers  sync.WaitGroup
	ready    chan struct{}
	done     chan struct{}
	closeErr error
}

func (s *Server) MaxRooms() int { return s.config.MaxRooms }

// Ready closes after the transport completes its first poll.
func (s *Server) Ready() <-chan struct{} { return s.ready }

// PeerCount is the last completed transport poll's number of accepted peers,
// including peers that have not yet joined a room.
func (s *Server) PeerCount() int { return int(s.peerCount.Load()) }

// ServerLimits describes the effective admission and polling limits without
// exposing the transport, the authorization callback, or live connection state.
type ServerLimits struct {
	PollInterval        string             `json:"poll_interval"`
	JoinTimeout         string             `json:"join_timeout"`
	MaxRooms            int                `json:"max_rooms"`
	MaxConnections      int                `json:"max_connections"`
	MaxMessagesPerPoll  int                `json:"max_messages_per_poll"`
	ReceiveQuota        ReceiveQuotaConfig `json:"receive_quota"`
	SendBudget          SendBudgetConfig   `json:"send_budget"`
	SplitReliableLanes  bool               `json:"split_reliable_lanes"`
	RequireReservations bool               `json:"require_reservations"`
}

func (s *Server) Limits() ServerLimits {
	config := s.config
	return ServerLimits{PollInterval: config.PollInterval.String(), JoinTimeout: config.JoinTimeout.String(),
		MaxRooms: config.MaxRooms, MaxConnections: config.MaxConnections, MaxMessagesPerPoll: config.MaxMessagesPerPoll,
		ReceiveQuota: config.ReceiveQuota, SendBudget: config.SendBudget, SplitReliableLanes: config.SplitReliableLanes,
		RequireReservations: config.RequireReservations}
}

// Validate checks connection admission, network timing and capacity limits.
func (config ServerConfig) Validate() error {
	validAdmissionMode := config.RequireReservations != (config.Authorize != nil)
	if !validAdmissionMode || config.PollInterval <= 0 ||
		config.PollInterval > time.Second || config.JoinTimeout <= config.PollInterval ||
		config.MaxRooms < 1 || config.MaxRooms > 4096 ||
		config.MaxConnections < 1 || config.MaxConnections > 4096 ||
		config.MaxMessagesPerPoll < 1 || config.MaxMessagesPerPoll > 4096 {
		return errors.New("invalid server configuration")
	}
	return errors.Join(config.ReceiveQuota.validate(), config.SendBudget.validate())
}

// NewServer takes ownership of transport on success.
func NewServer(transport Transport, config ServerConfig) (*Server, error) {
	if transport == nil {
		return nil, errors.New("transport is required")
	}
	var lanes LaneTransport
	if config.SplitReliableLanes {
		var ok bool
		lanes, ok = transport.(LaneTransport)
		if !ok {
			return nil, errors.New("split reliable lanes require a lane-capable transport")
		}
		if !config.SendBudget.enabled() {
			config.SendBudget = DefaultSendBudgetConfig()
		}
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Server{
		transport: transport, lanes: lanes, config: config, rooms: make(map[string]*Room),
		peers: make(map[Connection]*peer), ready: make(chan struct{}), done: make(chan struct{}),
	}, nil
}

// AddRoom registers an independent world before or during Run. The calling
// service controls who can create rooms. The server owns registered worlds.
func (s *Server) AddRoom(name string, options RoomOptions) (*Room, error) {
	if !validRoomName(name) {
		return nil, errors.New("invalid room name")
	}
	s.mu.Lock()
	_, present := s.rooms[name]
	if s.stopping || present || len(s.rooms) >= s.config.MaxRooms {
		s.mu.Unlock()
		return nil, errors.New("room name is occupied or room registration is unavailable")
	}
	s.rooms[name] = nil // Reserve the name while the caller creates its world.
	s.workers.Add(1)
	s.mu.Unlock()
	defer s.workers.Done()

	room, err := newRoom(name, options)
	if err == nil && options.Recovery != nil && options.Recovery.Publish != nil {
		err = publishRecoveredRoom(room, options.Recovery.Publish)
	}
	s.mu.Lock()
	if err != nil {
		delete(s.rooms, name)
		s.mu.Unlock()
		if room != nil {
			room.finish(err)
			return nil, room.Err()
		}
		return nil, err
	}
	if s.stopping {
		delete(s.rooms, name)
		s.mu.Unlock()
		room.finish(nil)
		return nil, errors.Join(errors.New("server is shutting down"), room.Err())
	}
	room.requireReservations = s.config.RequireReservations
	room.actionTrace = s.config.ActionTrace
	room.tickDurations = &s.tickDurations[room.epoch%uint64(len(s.tickDurations))]
	s.rooms[name] = room
	if s.started {
		s.startRoom(room)
	}
	s.mu.Unlock()
	return room, nil
}

func publishRecoveredRoom(room *Room, publish func(*Room) error) (err error) {
	operation := "publish recovered authority"
	defer recoverRoomPanic(&err, &operation, room.tick)
	return publish(room)
}

// Room returns the currently registered instance, including its closing state.
func (s *Server) Room(name string) (*Room, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	room := s.rooms[name]
	return room, room != nil
}

func (s *Server) startRoom(room *Room) {
	ctx, cancel := context.WithCancel(s.runCtx)
	room.cancel = cancel
	room.started.Store(true)
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		defer cancel()
		room.run(ctx)
	}()
}

// RemoveRoom closes the world and invalidates its sessions. An application
// service can reuse the room name after this returns.
func (s *Server) RemoveRoom(name string) error {
	s.mu.Lock()
	room := s.rooms[name]
	if s.stopping || room == nil {
		s.mu.Unlock()
		if room != nil && room.Closed() {
			return room.Err()
		}
		return errors.New("room is unavailable")
	}
	s.rooms[name] = nil
	s.workers.Add(1)
	cancel := room.cancel
	s.mu.Unlock()
	defer s.workers.Done()

	if cancel == nil {
		room.finish(nil)
	} else {
		cancel()
		<-room.done
	}
	s.mu.Lock()
	delete(s.rooms, name)
	s.mu.Unlock()
	return room.Err()
}

func validRoomName(name string) bool {
	if len(name) == 0 || len(name) > MaxRoomNameBytes {
		return false
	}
	for _, c := range []byte(name) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// Run drives the transport until ctx is canceled, Close is called, or the
// transport fails. Each room has an independent tick owner.
func (s *Server) Run(ctx context.Context) (runErr error) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("server already run or closed")
	}
	s.started = true
	ctx, s.cancel = context.WithCancel(ctx)
	s.runCtx = ctx
	for _, room := range s.rooms {
		if room != nil {
			s.startRoom(room)
		}
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.stopping = true
		s.cancel()
		s.mu.Unlock()
		s.workers.Wait()
		s.shutdown()
		runErr = errors.Join(runErr, s.closeErr)
	}()
	ticker := time.NewTicker(s.config.PollInterval)
	defer ticker.Stop()
	ready := s.ready
	for ctx.Err() == nil {
		if err := s.poll(time.Now()); err != nil {
			return err
		}
		if ready != nil {
			close(ready)
			ready = nil
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return nil
}

func (s *Server) Close() error {
	s.mu.Lock()
	if !s.started {
		s.started, s.stopping = true, true
		s.mu.Unlock()
		s.workers.Wait()
		for _, room := range s.rooms {
			room.finish(nil)
		}
		s.shutdown()
		return s.closeErr
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	<-s.done
	return s.closeErr
}

func (s *Server) shutdown() {
	s.peerCount.Store(0)
	s.closeErr = s.transport.Close()
	for name, room := range s.rooms {
		if err := room.Err(); err != nil {
			s.closeErr = errors.Join(s.closeErr, fmt.Errorf("room %s: %w", name, err))
		}
	}
	close(s.done)
}

func (s *Server) poll(now time.Time) error {
	if err := s.transport.Pump(); err != nil {
		return err
	}
	for range s.config.MaxMessagesPerPoll {
		event, ok, err := s.transport.Read()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		switch event.Kind {
		case Connected:
			if len(s.peers) >= s.config.MaxConnections {
				s.transport.Disconnect(event.Connection, false)
				continue
			}
			p := newPeer(event.Connection, 1)
			p.joinDeadline = now.Add(s.config.JoinTimeout)
			s.peers[event.Connection] = p
		case Disconnected:
			if p := s.peers[event.Connection]; p != nil {
				p.gone.Store(true)
				delete(s.peers, event.Connection)
			}
		case Message:
			if p := s.peers[event.Connection]; p != nil && s.acceptReceive(p, event, now) {
				s.receive(p, event.Data, event.Unreliable)
			}
		}
	}
	for id, p := range s.peers {
		waitingForAck := p.splitLanes && p.joined.Load() && !p.welcomeAcked
		handshakeExpired := (!p.joined.Load() || waitingForAck) && !now.Before(p.joinDeadline)
		if p.gone.Load() || handshakeExpired {
			if handshakeExpired && waitingForAck {
				s.sendMetrics.welcomeAckTimeouts.Add(1)
			}
			s.transport.Disconnect(id, false)
			p.gone.Store(true)
			delete(s.peers, id)
			continue
		}
		if p.room != nil && p.room.Closed() && !p.stop.Load() {
			p.fail(p.room.closedFailure())
		}
		if !s.flushAt(p, now) {
			s.transport.Disconnect(id, p.stop.Load() && !p.gone.Load())
			p.gone.Store(true)
			delete(s.peers, id)
		}
	}
	s.peerCount.Store(int32(len(s.peers)))
	return nil
}

func (s *Server) receive(p *peer, data []byte, unreliable bool) {
	if p.stop.Load() || p.gone.Load() {
		return
	}
	var packet wire.Packet
	decode := proto.UnmarshalOptions{DiscardUnknown: true, RecursionLimit: 16}
	if len(data) == 0 || len(data) > maxInboundPacketBytes || decode.Unmarshal(data, &packet) != nil {
		p.fail(wire.FailureCode_FAILURE_CODE_PROTOCOL)
		return
	}
	if p.room == nil {
		s.routeJoin(p, &packet)
		return
	}
	if ack := packet.GetWelcomeAck(); ack != nil {
		if expected := p.welcome.Load(); p.splitLanes && p.sentControl && !p.welcomeAcked && !unreliable &&
			expected != nil && ack.Epoch == expected.epoch && ack.BaselineTick == expected.baselineTick {
			p.welcomeAcked = true
			s.sendMetrics.welcomeAcks.Add(1)
		}
		return
	}
	if p.splitLanes && !p.welcomeAcked {
		return
	}
	if packet.GetSceneReady() != nil && unreliable {
		return
	}
	switch packet.Body.(type) {
	case *wire.Packet_Action, *wire.Packet_Move, *wire.Packet_Ping, *wire.Packet_Inputs, *wire.Packet_SceneReady:
		if p.room.actionTrace != nil {
			if action := packet.GetAction(); action != nil && action.Epoch == p.room.epoch {
				p.room.traceAction("received", ActorID(p.traceActor.Load()), action.Sequence, 0, action.Kind, 0, p.room.actionTrace.now())
			}
		}
		if p.room.submit(roomInput{peer: p, packet: &packet}) {
			return
		}
		if p.room.Closed() {
			p.fail(p.room.closedFailure())
		} else if packet.GetAction() != nil || packet.GetInputs() != nil || packet.GetSceneReady() != nil {
			p.fail(wire.FailureCode_FAILURE_CODE_OVERLOADED)
		}
	default:
		p.fail(wire.FailureCode_FAILURE_CODE_PROTOCOL)
	}
}

func (s *Server) routeJoin(p *peer, packet *wire.Packet) {
	join := packet.GetJoin()
	if join == nil || join.Version != ProtocolVersion || !validRoomName(join.Room) ||
		len(join.Ticket) > MaxTicketBytes ||
		len(join.ResumeToken) != 0 && (len(join.ResumeToken) != resumeTokenBytes || len(join.Ticket) != 0) {
		p.fail(wire.FailureCode_FAILURE_CODE_PROTOCOL)
		return
	}
	s.mu.RLock()
	room, pending := s.rooms[join.Room]
	s.mu.RUnlock()
	if room == nil {
		code := wire.FailureCode_FAILURE_CODE_ROOM_NOT_FOUND
		if pending && len(join.ResumeToken) != 0 {
			code = wire.FailureCode_FAILURE_CODE_OVERLOADED
		}
		p.fail(code)
		return
	}
	var admission Admission
	if len(join.ResumeToken) == 0 && !s.config.RequireReservations {
		var err error
		admission, err = s.config.Authorize(join.Room, join.Ticket)
		if err != nil || !validAdmission(admission) {
			p.fail(wire.FailureCode_FAILURE_CODE_UNAUTHORIZED)
			return
		}
		admission.ActorData = slices.Clone(admission.ActorData)
	}
	if s.lanes != nil {
		if err := s.lanes.ConfigureLanes(p.id); err != nil {
			p.fail(wire.FailureCode_FAILURE_CODE_OVERLOADED)
			return
		}
		p.splitLanes = true
	}
	p.room = room
	p.reliable = make(chan []byte, room.config.ReliableQueueSize)
	if !room.submit(roomInput{peer: p, packet: packet, admission: admission}) {
		code := wire.FailureCode_FAILURE_CODE_OVERLOADED
		if room.Closed() {
			code = room.closedFailure()
		}
		p.fail(code)
	}
}

func (s *Server) flushReliable(p *peer, queue <-chan []byte, staged *[]byte, limit int, lane uint8, now time.Time) int {
	for sent := 0; sent < limit; sent++ {
		if *staged == nil {
			select {
			case *staged = <-queue:
			default:
				return sent
			}
		}
		size := len(*staged)
		if lane == StateLane {
			if s.config.SendBudget.enabled() && float64(size) > p.send.state {
				s.sendMetrics.stateBudgetWaits.Add(1)
				return sent
			}
			if !s.nativeSendRoom(p, now, StateLane, size) {
				s.sendMetrics.nativeStateWaits.Add(1)
				return sent
			}
		}
		if !s.sendPayload(p, *staged, Reliable, lane) {
			return sent // This queue retains its exact head for the next poll.
		}
		if lane == StateLane {
			if s.config.SendBudget.enabled() {
				p.send.state -= float64(size)
			}
			s.sendMetrics.stateBytes.Add(uint64(size))
		} else {
			s.sendMetrics.controlBytes.Add(uint64(size))
			if s.config.ActionTrace != nil {
				p.traceAcceptedControl(*staged)
			}
		}
		*staged = nil
	}
	return limit
}

func (s *Server) sendPayload(p *peer, data []byte, delivery Delivery, lane uint8) bool {
	var accepted bool
	var err error
	if p.splitLanes && lane == StateLane {
		accepted, err = s.lanes.SendLane(p.id, data, delivery, StateLane)
	} else {
		accepted, err = s.transport.Send(p.id, data, delivery)
	}
	if err != nil {
		p.gone.Store(true)
		return false
	}
	if !accepted {
		s.sendMetrics.nativeRefusals.Add(1)
		return false
	}
	if p.splitLanes && p.send.sampleOK {
		p.send.accepted(lane, delivery, len(data))
	}
	return accepted
}

func (s *Server) canSendRealtime(p *peer, size int, now time.Time) bool {
	ok := (!s.config.SendBudget.enabled() || float64(size) <= p.send.realtime) &&
		s.nativeSendRoom(p, now, ControlLane, size)
	if !ok {
		s.sendMetrics.realtimeSkips.Add(1)
	}
	return ok
}

// A complete snapshot is admitted as one unit. Native refusal during the
// attempt still leaves the client on its last complete snapshot.
func (s *Server) sendRealtime(p *peer, data []byte) bool {
	if !s.sendPayload(p, data, Unreliable, ControlLane) {
		return false
	}
	if s.config.SendBudget.enabled() {
		p.send.realtime -= float64(len(data))
	}
	s.sendMetrics.realtimeBytes.Add(uint64(len(data)))
	return true
}

func (s *Server) flush(p *peer) bool {
	return s.flushAt(p, time.Now())
}

func (s *Server) flushAt(p *peer, now time.Time) bool {
	const budget = 8
	if s.config.SendBudget.enabled() {
		p.send.refill(now, s.config.SendBudget)
	}
	controlLimit := budget
	readyForState := !p.splitLanes || p.welcomeAcked
	if readyForState && (p.stagedPage != nil || len(p.pages) > 0) {
		controlLimit-- // Keep a send opportunity for a long-running transfer.
	}
	controls := s.flushReliable(p, p.reliable, &p.staged, controlLimit, ControlLane, now)
	if controls > 0 && !p.sentControl {
		p.sentControl = true
		if p.splitLanes && p.welcome.Load() != nil {
			p.joinDeadline = now.Add(s.config.JoinTimeout)
		}
	}
	if p.gone.Load() {
		return false
	}
	if p.stop.Load() {
		return p.staged != nil || len(p.reliable) != 0
	}
	if !readyForState {
		return true
	}
	if pong := p.pong.Swap(nil); pong != nil {
		if s.sendPayload(p, pong.data, Unreliable, ControlLane) {
			s.sendMetrics.controlBytes.Add(uint64(len(pong.data)))
		}
	}
	if p.gone.Load() {
		return false
	}
	snapshot := p.snapshot.Swap(nil)
	if snapshot != nil && snapshot.data != nil && s.canSendRealtime(p, len(snapshot.data), now) {
		s.sendRealtime(p, snapshot.data)
	}
	if p.gone.Load() {
		return false
	}
	// Receive-side record assembly starts with Welcome. The room can enqueue
	// Welcome and a deferred baseline between two polls of these queues.
	if p.sentControl {
		s.flushReliable(p, p.pages, &p.stagedPage, min(recordBurst, budget-controls), StateLane, now)
	}
	// A fragmented snapshot uses the latest slot as one unit. Once a part is
	// refused, no later part of that snapshot can complete the client's view.
	if snapshot != nil && len(snapshot.parts) != 0 && p.sentControl && p.staged == nil && !p.gone.Load() &&
		s.canSendRealtime(p, snapshot.fragmentBytes(), now) {
		for _, part := range snapshot.parts {
			if !s.sendRealtime(p, part) {
				break
			}
		}
	}
	// Disposable effects never wait behind a refused send or consume reliable
	// queue capacity. A congested transport can drop this attempt as well.
	if disposable := p.unreliableEvents.Swap(nil); disposable != nil && p.sentControl && p.staged == nil &&
		p.stagedPage == nil && !p.gone.Load() && s.canSendRealtime(p, len(disposable.data), now) {
		s.sendRealtime(p, disposable.data)
	}
	if !s.config.SendBudget.enabled() {
		if projection := p.recordProjection.Swap(nil); projection != nil && p.sentControl && p.staged == nil && p.stagedPage == nil && !p.gone.Load() {
			s.sendRealtime(p, projection.data)
		}
	} else if projection := p.recordProjection.Load(); projection != nil && p.sentControl && p.staged == nil &&
		!p.gone.Load() && s.canSendRealtime(p, len(projection.data), now) {
		if p.recordProjection.CompareAndSwap(projection, nil) {
			s.sendRealtime(p, projection.data)
		}
	}
	return !p.gone.Load()
}
