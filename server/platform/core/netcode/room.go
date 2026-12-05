package netcode

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

type RoomOptions struct {
	Config   RoomConfig
	Initial  []byte
	NewWorld WorldFactory
	// DeferWorldStart holds the first tick until the host supplies the
	// committed instance data through StartWorld.
	DeferWorldStart bool
	// StateSchemas publishes the field contracts used by typed room records.
	StateSchemas []*StateSchema
	// StateGraphs publishes the contracts used by bound object graphs.
	StateGraphs []*StateGraph
	// SignalNames are the requests handled through TickInput.Signals.
	// A room with no registered names accepts no server signals.
	SignalNames []string
	// Actions optionally restrict client actions to the registered kinds.
	// With no action declarations from the mode or its plugins, nil lets
	// World.Step handle any command that passes the standard limits.
	// An explicit empty list with no plugin actions rejects all client actions.
	Actions []ActionRegistration
	// Plugins contribute instance-local lifecycle hooks and action validation.
	Plugins []*RoomPlugin
	// Record receives the replay header, every applied tick and a footer on clean shutdown.
	// The caller owns the writer and its lifecycle.
	Record io.Writer
	// RecordDirectory opens a separate room-owned file per room epoch.
	RecordDirectory string
	// A positive RecordQueueSize moves encoding and I/O off the tick. Queue
	// exhaustion stops recording at a verified prefix while the room runs on.
	RecordQueueSize int
	Ruleset         string
	// CommitEvents durably records external effects before any snapshot, action
	// result, checkpoint or replay of this tick becomes visible. An error stops
	// the room at its last published tick. Only eventful ticks call this hook.
	// Treat RoomEvents as read-only.
	CommitEvents func(context.Context, RoomEvents) error
	// ObserveEvents may enqueue trusted gameplay effects. It runs in the room
	// loop and must complete without blocking I/O or modifying the frame.
	ObserveEvents func(RoomEvents) error
	// ObserveSeats receives newly welcomed links and terminal departures. It
	// runs on the room goroutine and must hand off without blocking or I/O.
	ObserveSeats func(SeatLifecycleEvent)
	// VisibleActor decides which other actors a receiver sees. The room invokes
	// it on the tick goroutine with authoritative states. The receiver always
	// sees itself. A spatial actor grid selects local candidates first.
	VisibleActor func(receiver, other ActorState) bool
	// VisibleRecord further restricts the read-only record view for a receiver.
	// For a state graph, the record contains its collection, root ID and owner.
	// The decision applies to every node, field and relation in that root.
	VisibleRecord func(receiver ActorState, record RoomRecord) bool
	// ProjectionPriority ranks visible, reliably anchored discardable fields for
	// this receiver. The callback runs on the room tick and must treat its inputs
	// as read-only. A nil callback uses the normal round-robin publication.
	ProjectionPriority func(receiver ActorState, record RoomRecord) RecordProjectionPriority
	// InspectState projects explicitly exposed operational data. It runs only
	// on expanded inspection requests and must be safe for concurrent readers.
	InspectState func(RoomInspectionSource) (map[string]any, error)
	// Active is checked before each tick. Returning false retires this room.
	// A host can use it to fence a lost lease without putting I/O in the tick.
	Active func() bool
	// Recovery enables completed authority checkpoints for a supported world.
	Recovery *RoomRecovery
	// EndWhenVacant ends a played room as soon as its last live link leaves,
	// before a disconnected seat or unconsumed ticket can join again.
	EndWhenVacant bool
	// ReservationDeadline ends issuance of new reservations. Existing tickets
	// keep their original deadlines.
	ReservationDeadline time.Time
	// EntryDeadline bounds ticket lifetimes and records the first-entry
	// deadline for the world. Attached seats can still reconnect.
	EntryDeadline time.Time
}

type RoomEvents struct {
	Room       string
	Epoch      uint64
	Tick       Tick
	OccurredAt time.Time
	Members    []RoomMember
	Events     []WorldEvent
	checkpoint func() (RoomResultCheckpoint, error)
}

func (batch RoomEvents) forHook(isolate bool) RoomEvents {
	if !isolate {
		return batch
	}
	// Keep hook-owned event data separate from the publication frame.
	batch.Members = slices.Clone(batch.Members)
	batch.Events = slices.Clone(batch.Events)
	for i, event := range batch.Events {
		event = event.cloneData()
		if recipients := event.Recipients; recipients != nil {
			event.Recipients = &EventRecipients{Only: slices.Clone(recipients.Only), Except: slices.Clone(recipients.Except)}
		}
		batch.Events[i] = event
	}
	return batch
}

type roomInput struct {
	peer      *peer
	packet    *wire.Packet
	admission Admission // Set by the network loop during a fresh join.
}

type seat struct {
	id                ActorID
	principal         string
	linkVersion       uint64
	lifecycleSequence uint64
	checkpoint        *ActorCheckpoint
	token             [resumeTokenBytes]byte
	resumeHash        [sha256.Size]byte
	peer              *peer
	expires           Tick
	reconnect         ReconnectRetention
	reconnectDeadline time.Time // Original absolute deadline after link loss.
	resumeBy          time.Time // Wall-clock deadline for the initial restored link.
	resumeTogether    bool      // Linked at the authority checkpoint.
	deviceHandoff     bool      // An authenticated replacement is joining the same seat.
	welcomed          bool
	baselineTick      Tick
	observedSnapshot  Tick
	sceneReady        bool
	move              Direction
	proposedPosition  *SpatialPosition
	moveTick          Tick
	moveSequence      uint64
	stepInputs        seatInputs
	actionSeq         uint64
	results           []wire.ActionResult
	deferredActions   []deferredAction
	lastPing          Tick
	records           *recordSelection
	regionView        regionViewCache
	recordTransfer    *recordTransfer
	recordRevision    Tick // Last record tick enqueued to this connection (including Welcome).
	recordsThrough    Tick // Latest authority tick covered by the enqueued record view.
	recordEvents      recordEventQueue
	projectionAnchors []recordProjectionAnchor
	projectionStart   regionRecordKey
	projectionCursor  regionRecordKey
	projectionRank    projectionWindow

	membershipAdmitted bool
	membershipHidden   bool
}

type Room struct {
	name               string
	epoch              uint64
	config             RoomConfig
	stateContracts     *wire.StateContracts
	graphCollections   map[string]struct{}
	projectionFields   recordProjectionFields
	latest             *historyBuffer
	world              World
	inbox              chan roomInput
	journal            *journalWriter
	commitEvents       func(context.Context, RoomEvents) error
	observe            func(RoomEvents) error
	observeSeats       func(SeatLifecycleEvent)
	endWhenVacant      bool
	pendingWorldWork   bool
	hadLivePlayer      bool
	visible            func(receiver, other ActorState) bool
	visibleRecord      func(receiver ActorState, record RoomRecord) bool
	projectionPriority func(receiver ActorState, record RoomRecord) RecordProjectionPriority
	inspectState       func(RoomInspectionSource) (map[string]any, error)
	active             func() bool
	checkpointRequests chan chan checkpointResponse
	checkpointRuleset  string
	checkpointReady    func() bool
	checkpointInitial  [sha256.Size]byte
	checkpointSchema   [sha256.Size]byte
	recoveryAuthority  string
	restoredCheckpoint [sha256.Size]byte
	checkRestoredSeat  func(context.Context, string) (bool, error)
	signals            *signalQueue
	actions            map[uint32]registeredAction
	actionTrace        *ActionTrace // Assigned before either loop can process traffic.
	plugins            roomPlugins
	done               chan struct{}
	err                atomic.Pointer[error]
	terminalSeatReason SeatLeaveReason    // Set by finishSeats before closing done.
	cancel             context.CancelFunc // The server registry owns this field.
	started            atomic.Bool
	termination        atomic.Pointer[roomTerminationPlan]
	terminationWake    chan struct{}
	steps              atomic.Uint64
	tickDurations      *tickDurationShard
	regionTelemetry    regionTelemetry
	stepNS             atomic.Uint64
	maxNS              atomic.Uint64
	late               atomic.Uint64
	dropped            atomic.Uint64
	pongReplies        atomic.Uint64
	viewSamples        atomic.Uint64
	viewFallbacks      atomic.Uint64

	seatObserverFailures   atomic.Uint64
	actionPolicyBusy       atomic.Bool
	actionObserverFailures atomic.Uint64

	requireReservations bool // Set before the server starts the room.
	control             chan func(*TickInput) error
	occupancy           atomic.Pointer[RoomOccupancy]
	members             atomic.Pointer[[]RoomMember]
	membership          roomMembership
	worldState          atomic.Pointer[WorldStateInput]
	worldStart          chan []byte
	worldStartSet       atomic.Bool

	// The room loop owns all fields below.
	initialWorldData    []byte
	tick                Tick
	nextActor           ActorID
	seats               map[ActorID]*seat
	publicRegions       regionViewCache
	byPeer              map[*peer]*seat
	byToken             map[[sha256.Size]byte]*seat
	identities          map[string]*seat
	reservations        map[[seatTicketBytes]byte]pendingSeat
	accepting           bool
	seatLimit           int
	reservationTTL      time.Duration
	reservationDeadline time.Time
	entryDeadline       time.Time
	membersChanged      bool
	membershipDirty     bool
	terminationTick     Tick
	waitingForResume    bool
	resumeTogetherUntil time.Time
	stateRevision       uint64
	chunkActivity       chunkActivity
	nextChunks          []ChunkChange
	nextSeats           []SeatChange
	actionObservations  chan ActionHookResult
	stopActionObserver  context.CancelFunc

	recordInterval       Tick
	nextRecordPublish    Tick
	recordPublishThrough Tick // Latest tick selected for projection by the room's publication schedule.
	projectionRequested  Tick
}

func newRoom(name string, options RoomOptions) (*Room, error) {
	if err := options.Config.validate(); err != nil {
		return nil, err
	}
	contracts, err := stateContracts(options.StateSchemas, options.StateGraphs)
	if err != nil {
		return nil, err
	}
	var graphCollections map[string]struct{}
	if len(options.StateGraphs) != 0 {
		graphCollections = make(map[string]struct{}, len(options.StateGraphs))
		for _, graph := range options.StateGraphs {
			graphCollections[graph.collection] = struct{}{}
		}
	}
	signals, err := newSignalQueue(options.SignalNames)
	if err != nil {
		return nil, err
	}
	actions, err := registeredActions(options.Actions)
	if err != nil {
		return nil, err
	}
	var epochBytes [8]byte
	if _, err := rand.Read(epochBytes[:]); err != nil {
		return nil, err
	}
	epoch := max(1, binary.LittleEndian.Uint64(epochBytes[:]))
	var checkpoint *roomCheckpoint
	var initialHash [sha256.Size]byte
	var contractsHash [sha256.Size]byte
	if options.Recovery != nil {
		if options.EndWhenVacant || options.Ruleset == "" || len(options.Plugins) != 0 || signals != nil && !options.Recovery.RetrySignals ||
			options.Recovery.Publish != nil && len(options.Recovery.Checkpoint) == 0 {
			return nil, ErrRoomRecoveryUnsupported
		}
		initialHash = sha256.Sum256(options.Initial)
		contractsHash, err = checkpointContractFingerprint(contracts, options.SignalNames)
		if err != nil {
			return nil, fmt.Errorf("fingerprint room state contracts: %w", err)
		}
		if len(options.Recovery.Checkpoint) != 0 {
			if options.DeferWorldStart {
				return nil, ErrRoomRecoveryUnsupported
			}
			checkpoint, err = decodeRoomCheckpoint(options.Recovery.Checkpoint)
			if err != nil {
				return nil, err
			}
			if checkpoint.Room != name || checkpoint.Ruleset != options.Ruleset ||
				checkpoint.Config != options.Config || checkpoint.Initial != initialHash {
				return nil, errors.New("authority checkpoint belongs to a different room or ruleset configuration")
			}
			if checkpoint.StateContracts != contractsHash {
				return nil, errors.New("authority checkpoint belongs to different room state contracts")
			}
			epoch = checkpoint.Epoch
		}
	}
	plugins, actions, err := setupRoomPlugins(name, epoch, options.Plugins, actions)
	if err != nil {
		return nil, plugins.shutdown(nil, 0, err)
	}
	if err := runPluginHooks(plugins.create.before, RoomPluginLifecycle{}, 0); err != nil {
		return nil, plugins.shutdown(nil, 0, err)
	}
	world, initial, err := prepareWorld(options.Config, options.Initial, options.NewWorld)
	if err != nil {
		return nil, plugins.shutdown(nil, 0, err)
	}
	fields := projectionFields(contracts)
	if err := fields.markLifetimes(0, initial, nil, nil); err != nil {
		return nil, plugins.shutdown(world, 0, err)
	}
	if err := runPluginHooks(plugins.create.after, RoomPluginLifecycle{}, 0); err != nil {
		return nil, plugins.shutdown(world, 0, err)
	}
	room := &Room{
		name: name, epoch: epoch, config: options.Config, stateContracts: contracts, graphCollections: graphCollections, projectionFields: fields,
		latest: newHistory(options.Config.RewindTicks, initial),
		world:  world, inbox: make(chan roomInput, options.Config.InboxSize),
		commitEvents: options.CommitEvents, observe: options.ObserveEvents, observeSeats: options.ObserveSeats,
		endWhenVacant: options.EndWhenVacant,
		visible:       options.VisibleActor, visibleRecord: options.VisibleRecord, active: options.Active,
		projectionPriority: options.ProjectionPriority,
		inspectState:       options.InspectState,
		signals:            signals, actions: actions, plugins: plugins, done: make(chan struct{}), control: make(chan func(*TickInput) error, 64),
		nextActor: 1, seats: make(map[ActorID]*seat), byPeer: make(map[*peer]*seat),
		byToken: make(map[[sha256.Size]byte]*seat), identities: make(map[string]*seat),
		reservations: make(map[[seatTicketBytes]byte]pendingSeat), accepting: true, seatLimit: options.Config.MaxPlayers,
		reservationTTL: DefaultReservationTTL, reservationDeadline: options.ReservationDeadline,
		entryDeadline: options.EntryDeadline, membersChanged: true,
		membership:      roomMembership{changed: make(chan struct{})},
		terminationWake: make(chan struct{}, 1),
		recordInterval:  Tick(options.Config.RecordIntervalTicks), nextRecordPublish: Tick(options.Config.RecordIntervalTicks),
	}
	if options.DeferWorldStart {
		room.worldStart = make(chan []byte, 1)
	}
	actorBufferTicks := retainedActionHistoryTicks(actions, options.Config.TicksPerSecond)
	room.latest.bufferedActors = make([]bufferedActorFrame, actorBufferTicks)
	var base *checkpointSimulation
	if options.Recovery != nil {
		if _, ok := world.(ReplayCheckpointWorld); !ok {
			return nil, plugins.shutdown(world, 0, ErrRoomRecoveryUnsupported)
		}
		room.checkpointRequests = make(chan chan checkpointResponse, 1)
		room.checkpointRuleset, room.checkpointInitial = options.Ruleset, initialHash
		room.checkpointReady = options.Recovery.ReadyToCapture
		room.checkpointSchema = contractsHash
		room.recoveryAuthority = options.Recovery.Authority
		if checkpoint != nil {
			initial, err = room.restoreCheckpoint(checkpoint, initial.RegionGrid)
			if err != nil {
				return nil, plugins.shutdown(world, 0, err)
			}
			base = &checkpoint.Simulation
			room.restoredCheckpoint = sha256.Sum256(options.Recovery.Checkpoint)
			if !options.Recovery.ResumeBy.IsZero() {
				room.waitForOriginalSeat(options.Recovery.ResumeBy)
				room.checkRestoredSeat = options.Recovery.CheckResume
			}
		}
	}
	room.journal, err = newJournalWriter(name, epoch, options, initial, base, actorBufferTicks)
	if err != nil {
		return nil, plugins.shutdown(world, 0, err)
	}
	room.pendingWorldWork = initial.PendingWorldWork
	room.updateOccupancy()
	return room, nil
}

func (r *Room) Name() string  { return r.name }
func (r *Room) Epoch() uint64 { return r.epoch }

func (r *Room) State() (Tick, []ActorState) {
	return r.latest.state()
}

func (r *Room) HistoricalActor(tick Tick, id ActorID) (ActorState, Tick, bool) {
	return r.latest.ActorAt(tick, id)
}

func (r *Room) HistoricalRecord(tick Tick, collection, id string) (RoomRecord, Tick, bool) {
	return r.latest.RecordAt(tick, collection, id)
}

func (r *Room) HistoricalRegion(tick Tick, collection, id string) (RegionChange, Tick, bool) {
	return r.latest.RegionAt(tick, collection, id)
}

// Err reports a room failure independently of the other rooms.
func (r *Room) Err() error {
	if err := r.err.Load(); err != nil {
		return *err
	}
	return nil
}

func (r *Room) Closed() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// closedFailure is only called after Closed reports completion.
func (r *Room) closedFailure() wire.FailureCode {
	if plan := r.termination.Load(); plan != nil && plan.reason == RoomTerminationClosed {
		return wire.FailureCode_FAILURE_CODE_ROOM_CLOSED
	}
	if r.terminalSeatReason == SeatAuthorityLost {
		return wire.FailureCode_FAILURE_CODE_ROOM_AUTHORITY_LOST
	}
	if r.terminalSeatReason == SeatRoomFailed {
		return wire.FailureCode_FAILURE_CODE_ROOM_FAILED
	}
	return wire.FailureCode_FAILURE_CODE_ROOM_CLOSED
}

// Done is closed once the room can no longer publish authoritative state.
func (r *Room) Done() <-chan struct{} { return r.done }

func (r *Room) submit(input roomInput) bool {
	p := input.peer
	if r.Closed() || p.gone.Load() || p.stop.Load() {
		return false
	}
	if p.waiting.Add(1) > int32(r.config.PeerInboxSize) {
		p.waiting.Add(-1)
		r.dropped.Add(1)
		return false
	}
	select {
	case r.inbox <- input:
		return true
	default:
		p.waiting.Add(-1)
		r.dropped.Add(1)
		return false
	}
}

func (r *Room) run(ctx context.Context) {
	var err error
	seatReason := SeatRoomClosed
	defer func() { r.finishSeats(err, seatReason) }()
	operation := "run room"
	defer recoverRoomPanic(&err, &operation, 0)
	if r.worldStart != nil {
		select {
		case r.initialWorldData = <-r.worldStart:
		case <-ctx.Done():
			return
		}
	}
	interval := time.Second / time.Duration(r.config.TicksPerSecond)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var terminationTimer *time.Timer
	var terminationDeadline <-chan time.Time
	defer func() {
		if terminationTimer != nil {
			terminationTimer.Stop()
		}
	}()
	deadline := time.Now().Add(interval)
	for {
		select {
		case <-ctx.Done():
			return
		case reply := <-r.checkpointRequests:
			data, failure := r.captureCheckpoint()
			reply <- checkpointResponse{data, failure}
		case <-r.terminationWake:
			terminationTimer = time.NewTimer(time.Until(r.termination.Load().deadline))
			terminationDeadline = terminationTimer.C
		case <-terminationDeadline:
			if r.active != nil && !r.active() {
				seatReason = SeatAuthorityLost
			}
			return
		case <-ticker.C:
			// Catch up a short scheduling delay while keeping the simulated delta fixed.
			now := time.Now()
			for steps := 0; steps < 4 && !now.Before(deadline); steps++ {
				operation = "check room activity"
				if r.active != nil && !r.active() {
					seatReason = SeatAuthorityLost
					return
				}
				operation = "run room"
				started := time.Now()
				wasWaiting := r.waitingForResume
				if err = r.advance(ctx); err != nil {
					switch err {
					case errRoomAuthorityLost:
						seatReason = SeatAuthorityLost
						err = nil
					case errRoomTerminationElapsed, errRestoredRoomResumeElapsed, errRoomVacated:
						err = nil
					}
					return
				}
				if !r.waitingForResume {
					r.recordStep(time.Since(started), interval)
				}
				if wasWaiting {
					deadline = time.Now().Add(interval)
					break
				}
				deadline = deadline.Add(interval)
			}
			if deadline.Before(now) {
				deadline = now.Add(interval)
			}
		}
	}
}

type RoomMetrics struct {
	Region          *RegionMetrics `json:"region,omitempty"`
	RecordingFailed bool           `json:"recording_failed"`
	Tick            uint64         `json:"tick"`
	MeanStepMillis  float64        `json:"mean_step_ms"`
	PeakStepMillis  float64        `json:"peak_step_ms"`
	SlowSteps       uint64         `json:"slow_steps"`
	DroppedInputs   uint64         `json:"dropped_inputs"`
	InputQueue      int            `json:"input_queue"`
	ControlQueue    int            `json:"control_queue"`
	PongReplies     uint64         `json:"pong_replies"`
	ViewSamples     uint64         `json:"view_samples"`
	ViewFallbacks   uint64         `json:"view_fallbacks"`

	SeatObserverFailures   uint64 `json:"seat_observer_failures,omitempty"`
	ActionObserverFailures uint64 `json:"action_observer_failures,omitempty"`
}

func (r *Room) Metrics() RoomMetrics {
	tick := r.steps.Load()
	return RoomMetrics{Region: r.regionTelemetry.snapshot(), RecordingFailed: r.RecordingError() != nil, Tick: tick, MeanStepMillis: float64(r.stepNS.Load()) / float64(max(tick, 1)) / 1e6,
		PeakStepMillis: float64(r.maxNS.Load()) / 1e6, SlowSteps: r.late.Load(), DroppedInputs: r.dropped.Load(),
		InputQueue: len(r.inbox), ControlQueue: len(r.control), PongReplies: r.pongReplies.Load(),
		ViewSamples: r.viewSamples.Load(), ViewFallbacks: r.viewFallbacks.Load(), SeatObserverFailures: r.seatObserverFailures.Load(),
		ActionObserverFailures: r.actionObserverFailures.Load()}
}

func (r *Room) recordStep(duration, budget time.Duration) {
	if r.tickDurations != nil {
		r.tickDurations.observe(duration)
	}
	ns := uint64(duration.Nanoseconds())
	r.steps.Add(1)
	r.stepNS.Add(ns)
	if ns > r.maxNS.Load() {
		r.maxNS.Store(ns) // Only the owning tick goroutine writes this value.
	}
	if duration > budget {
		r.late.Add(1)
	}
}

// RecordingError reports a background writer failure independently of the room loop.
func (r *Room) RecordingError() error {
	if r.journal != nil {
		if failure := r.journal.failure.Load(); failure != nil {
			return *failure
		}
	}
	return nil
}

func (r *Room) finish(err error) {
	r.finishSeats(err, SeatRoomClosed)
}

func (r *Room) finishSeats(err error, seatReason SeatLeaveReason) {
	if r.stopActionObserver != nil {
		r.stopActionObserver()
	}
	if r.signals != nil {
		r.signals.close()
	}
	if r.journal != nil {
		if err == nil {
			err = r.journal.finish(r.tick)
		} else {
			r.journal.drain()
			err = errors.Join(err, r.RecordingError())
		}
		if r.journal.file != nil {
			err = errors.Join(err, r.journal.file.Close())
		}
	}
	if len(r.plugins.leave.before) != 0 || len(r.plugins.leave.after) != 0 {
		for _, id := range slices.Sorted(maps.Keys(r.seats)) {
			seat := r.seats[id]
			member := seat.pluginPeer(r.tick)
			member.Departure = RoomPluginRoomClosed
			err = errors.Join(err, closePluginHooks(r.plugins.leave.before, member, r.tick), closePluginHooks(r.plugins.leave.after, member, r.tick))
		}
	}
	err = r.plugins.shutdown(r.world, r.tick, err)
	if err != nil {
		r.err.Store(&err)
		if seatReason == SeatRoomClosed {
			seatReason = SeatRoomFailed
		}
	}
	if r.observeSeats != nil {
		for _, id := range slices.Sorted(maps.Keys(r.seats)) {
			s := r.seats[id]
			if s.lifecycleSequence != 0 {
				r.observeSeat(s, r.tick, SeatLeft, seatReason)
			}
		}
	}
	r.terminalSeatReason = seatReason
	close(r.done)
}

func (r *Room) detachExpired(input *TickInput) error {
	for _, id := range slices.Sorted(maps.Keys(r.seats)) {
		s := r.seats[id]
		if s.peer != nil && (s.peer.gone.Load() || s.peer.stop.Load()) {
			if s.baselineTick == 0 {
				// No resume credential was issued to this seat.
				if err := r.removeSeat(s, input, RoomPluginLinkLost); err != nil {
					return err
				}
				continue
			}
			if err := r.disconnectSeat(s, input.Tick, RoomPluginLinkLost); err != nil {
				return err
			}
		}
		if s.peer == nil && s.reconnectExpired(input.Tick, time.Now()) {
			if err := r.removeSeat(s, input, RoomPluginResumeExpired); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Room) disconnectSeat(s *seat, tick Tick, departure RoomPluginDeparture) error {
	event := s.pluginPeer(tick)
	event.Departure = departure
	if err := runPluginHooks(r.plugins.disconnect.before, event, tick); err != nil {
		return err
	}
	delete(r.byPeer, s.peer)
	s.peer = nil
	r.membersChanged = true
	r.membershipDirty = r.membershipDirty || s.membershipAdmitted
	s.welcomed = false
	s.observedSnapshot = 0
	s.sceneReady = false
	s.resetRecords()
	// A restored link can drop again while parked for its cohort. It has
	// yet to receive a baseline and still owes the original wall deadline.
	if s.resumeBy.IsZero() {
		s.expires = tick + s.reconnect.ticks(r.config)
		s.reconnectDeadline = time.Now().Add(s.reconnect.duration(r.config))
	}
	s.move = Direction{}
	event.State = MemberReconnecting
	return runPluginHooks(r.plugins.disconnect.after, event, tick)
}

func (r *Room) join(ctx context.Context, in roomInput, join *wire.Join, input *TickInput) error {
	p := in.peer
	var s *seat
	hooks := &r.plugins.join
	resuming := len(join.ResumeToken) != 0
	if resuming {
		s = r.byToken[sha256.Sum256(join.ResumeToken)]
		if s == nil {
			p.fail(wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED)
			return nil
		}
		if !s.resumeBy.IsZero() {
			if r.checkRestoredSeat != nil {
				allowed, err := r.checkRestoredSeat(ctx, s.principal)
				if err != nil {
					p.fail(wire.FailureCode_FAILURE_CODE_OVERLOADED)
					return nil
				}
				if !allowed {
					p.fail(wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED)
					return r.removeSeat(s, input, RoomPluginLeft)
				}
			}
		}
		hooks = &r.plugins.reconnect
	} else {
		if r.waitingForResume {
			p.fail(wire.FailureCode_FAILURE_CODE_OVERLOADED)
			return nil
		}
		if !r.requireReservations && r.termination.Load() != nil {
			p.fail(wire.FailureCode_FAILURE_CODE_ROOM_CLOSED)
			return nil
		}
		if r.requireReservations {
			admission, ok := r.consumeReservation(join.Ticket, time.Now())
			if !ok {
				p.fail(wire.FailureCode_FAILURE_CODE_UNAUTHORIZED)
				return nil
			}
			in.admission = admission
		}
		if r.identities[in.admission.Principal] != nil {
			p.fail(wire.FailureCode_FAILURE_CODE_IDENTITY_IN_USE)
			return nil
		}
		limit := r.seatLimit
		if r.requireReservations {
			// A valid ticket already holds a slot in the world's capacity,
			// even if the room subsequently lowered its discovery limit.
			limit = r.config.MaxPlayers
		}
		if len(r.seats) >= limit || r.nextActor >= 1<<31 {
			p.fail(wire.FailureCode_FAILURE_CODE_ROOM_FULL)
			return nil
		}
		s = &seat{id: r.nextActor, principal: in.admission.Principal, checkpoint: in.admission.Checkpoint,
			membershipHidden: in.admission.HideMembership, reconnect: in.admission.Reconnect}
	}
	event := RoomPluginPeer{RoomMember: RoomMember{Principal: s.principal, Actor: s.id, State: MemberConnected}, Tick: input.Tick, Resuming: resuming}
	decision, err := r.allowJoin(event)
	if err != nil {
		return err
	}
	if !decision.Allow {
		p.failWithReason(wire.FailureCode_FAILURE_CODE_JOIN_REJECTED, decision.Reason)
		return nil
	}
	if resuming && s.peer == nil && s.reconnectExpired(input.Tick, time.Now()) {
		p.fail(wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED)
		return r.removeSeat(s, input, RoomPluginResumeExpired)
	}
	if resuming && s.peer != nil {
		// A valid reconnect credential takes ownership even if the old link
		// has yet to notice a silent disconnect.
		previous := s.peer
		if err := r.disconnectSeat(s, input.Tick, RoomPluginLinkReplaced); err != nil {
			return err
		}
		previous.gone.Store(true)
	}
	if err := runPluginHooks(hooks.before, event, input.Tick); err != nil {
		return err
	}
	if !resuming {
		s.results = make([]wire.ActionResult, r.config.ResultHistorySize)
		if _, err := rand.Read(s.token[:]); err != nil {
			return fmt.Errorf("generate session token: %w", err)
		}
		s.resumeHash = sha256.Sum256(s.token[:])
		r.nextActor++
		r.seats[s.id] = s
		r.identities[s.principal] = s
		r.byToken[s.resumeHash] = s
		input.Seats = append(input.Seats, SeatChange{Actor: s.id, Join: true, Initial: in.admission.ActorData})
	} else {
		copy(s.token[:], join.ResumeToken)
		s.reconnectDeadline = time.Time{}
		if !r.waitingForResume {
			s.resumeBy = time.Time{}
		}
	}
	s.peer = p
	s.deviceHandoff = false
	s.linkVersion++
	s.resetRecords()
	s.stepInputs.resume()
	r.membersChanged = true
	s.move = Direction{}
	s.lastPing = 0
	s.welcomed = false
	s.observedSnapshot = 0
	s.sceneReady = false
	r.byPeer[p] = s
	if r.actionTrace != nil {
		p.traceActor.Store(uint32(s.id))
	}
	return runPluginHooks(hooks.after, event, input.Tick)
}

func (r *Room) advance(ctx context.Context) (advanceErr error) {
	input := TickInput{Tick: r.tick + 1, ChunkChanges: r.nextChunks, Seats: r.nextSeats, InitialWorldData: r.initialWorldData}
	r.initialWorldData = nil
	r.nextSeats = nil
	plan := r.termination.Load()
	if plan != nil {
		if r.terminationTick != 0 && input.Tick > r.terminationTick {
			return errRoomTerminationElapsed
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, plan.deadline)
		defer cancel()
		if err := r.checkTerminationTick(ctx); err != nil {
			return err
		}
		if r.terminationTick == 0 {
			input.Termination = plan.notice(input.Tick, r.config.TicksPerSecond)
		}
	}
	actions := roomActionTick{parent: ctx}
	defer actions.stopPolicy()
	operation := "prepare room tick"
	defer recoverRoomPanic(&advanceErr, &operation, input.Tick)
	if state := r.worldState.Load(); state != nil && state.Revision > r.stateRevision {
		input.WorldState = state
	}
	if err := r.detachExpired(&input); err != nil {
		return err
	}
	if r.vacated() {
		return errRoomVacated
	}
	if len(r.reservations) != 0 {
		r.expireReservations(time.Now())
	}
	for range len(r.control) {
		if err := (<-r.control)(&input); err != nil {
			return err
		}
		if r.vacated() {
			return errRoomVacated
		}
	}
	for count := len(r.inbox); count > 0; count-- {
		in := <-r.inbox
		in.peer.waiting.Add(-1)
		if in.peer.gone.Load() || in.peer.stop.Load() {
			continue
		}
		if join := in.packet.GetJoin(); join != nil {
			if err := r.join(ctx, in, join, &input); err != nil {
				return err
			}
		} else if s := r.byPeer[in.peer]; s != nil && s.welcomed {
			if r.actionTrace != nil {
				if action := in.packet.GetAction(); action != nil && action.Epoch == r.epoch {
					r.traceAction("room_dequeued", s.id, action.Sequence, input.Tick, action.Kind, 0, r.actionTrace.now())
				}
			}
			r.accept(s, in.packet, &input, &actions)
		}
	}
	actions.stopPolicy()
	if r.waitingForResume {
		if len(r.seats) == 0 {
			return errRestoredRoomResumeElapsed
		}
		if !r.restoredSeatsReady(time.Now()) {
			r.nextSeats = input.Seats
			r.updateOccupancy()
			r.publishMembership()
			return nil
		}
		if r.active != nil && !r.active() {
			return errRoomAuthorityLost
		}
		for _, seat := range r.byPeer {
			seat.resumeBy = time.Time{}
		}
		r.waitingForResume = false
	}
	input.AdmissionsPending = len(r.reservations) != 0 ||
		!r.reservationDeadline.IsZero() && time.Now().Before(r.reservationDeadline)
	input.EntryDeadlineReached = !r.entryDeadline.IsZero() && !time.Now().Before(r.entryDeadline)
	ids := slices.Sorted(maps.Keys(r.seats))
	for _, id := range ids {
		s := r.seats[id]
		observing := s.peer != nil && !s.peer.gone.Load() && !s.peer.stop.Load()
		if !observing || input.Tick-s.moveTick > Tick(r.config.MoveTimeoutTicks) {
			s.move = Direction{}
			s.proposedPosition = nil
		}
		input.Players = append(input.Players, PlayerInput{Actor: id, Move: s.move, Position: s.proposedPosition,
			Observing: observing, Link: s.linkVersion, ObservedSnapshot: s.observedSnapshot, SceneReady: observing && s.sceneReady})
		s.proposedPosition = nil
		if observing && s.welcomed {
			input.Inputs = s.stepInputs.consume(input.Inputs, r.config.InputsPerTick)
		}
		r.collectDeferredActions(s, observing, &input, &actions)
	}
	slices.SortFunc(input.Seats, func(a, b SeatChange) int { return cmp.Compare(a.Actor, b.Actor) })
	slices.SortFunc(input.Commands, func(a, b Command) int {
		if a.Actor != b.Actor {
			if a.Actor < b.Actor {
				return -1
			}
			return 1
		}
		if a.Sequence < b.Sequence {
			return -1
		}
		if a.Sequence > b.Sequence {
			return 1
		}
		return 0
	})
	var signals []signalRequest
	if r.signals != nil {
		signals = r.signals.take(&input)
	}
	if plan != nil {
		if err := r.checkTerminationTick(ctx); err != nil {
			return err
		}
	}
	operation = "step world"
	var simulationStarted int64
	traceStep := r.actionTrace != nil && len(input.Commands) != 0
	if traceStep {
		simulationStarted = r.actionTrace.now()
	}
	input.WallTimeMS = time.Now().UnixMilli()
	frame, err := r.world.Step(input, r.latest)
	if traceStep {
		finished := r.actionTrace.now()
		for _, command := range input.Commands {
			r.traceAction("simulation_started", command.Actor, command.Sequence, input.Tick, command.Kind, 0, simulationStarted)
			r.traceAction("simulation_finished", command.Actor, command.Sequence, input.Tick, command.Kind, 0, finished)
		}
	}
	if err != nil {
		return fmt.Errorf("step world at tick %d: %w", input.Tick, err)
	}
	operation = "validate world output"
	frame, err = normalizeFrame(frame, input, r.config)
	if err != nil {
		return err
	}
	if err := r.latest.regions.validate(frame); err != nil {
		return fmt.Errorf("invalid regional world output at tick %d: %w", input.Tick, err)
	}
	if len(r.projectionFields) != 0 {
		previousRecords := r.latest.frames[r.tick%Tick(len(r.latest.frames))].records
		if err := r.projectionFields.markLifetimes(input.Tick, frame, previousRecords, r.latest.regions); err != nil {
			return fmt.Errorf("invalid projected world output at tick %d: %w", input.Tick, err)
		}
	}
	if plan != nil {
		if err := r.checkTerminationTick(ctx); err != nil {
			return err
		}
	}
	if plan == nil && len(frame.KickActors) != 0 && r.active != nil && !r.active() {
		return errRoomAuthorityLost
	}
	r.stageDeferredActions(input, frame, &actions)
	r.pendingWorldWork = frame.PendingWorldWork
	r.updateOccupancy()
	var batch RoomEvents
	hasEvents := len(frame.Events) != 0 && (r.commitEvents != nil || r.observe != nil)
	var isolateEvents bool
	if hasEvents {
		batch = RoomEvents{Room: r.name, Epoch: r.epoch, Tick: input.Tick, OccurredAt: time.Now().UTC(), Members: r.Members(), Events: frame.Events}
		isolateEvents = slices.ContainsFunc(frame.Events, func(event WorldEvent) bool {
			return event.Recipients != nil || event.Origin != nil
		})
		if r.commitEvents != nil {
			operation = "commit room events"
			if r.recoveryAuthority != "" {
				batch.checkpoint = func() (RoomResultCheckpoint, error) { return r.captureResultCheckpoint(input, frame, actions.denied) }
			}
			if err := r.commitEvents(ctx, batch.forHook(isolateEvents)); err != nil {
				return fmt.Errorf("commit events at tick %d: %w", input.Tick, err)
			}
			batch.checkpoint = nil
		}
	}
	if r.journal != nil {
		operation = "record room tick"
		if err := r.journal.append(input, frame, actions.audit); err != nil {
			return err
		}
	}
	operation = "apply world frame"
	r.tick = input.Tick
	if input.WorldState != nil {
		r.stateRevision = input.WorldState.Revision
	}
	if input.Termination != nil {
		r.terminationTick = input.Termination.DeadlineTick
	}
	frame.Records = r.latest.append(r.tick, frame)
	for index := range frame.Actors {
		actor := &frame.Actors[index]
		owner := actor.ControlledBy
		if owner == 0 {
			owner = actor.ID
		}
		if seat := r.seats[owner]; seat != nil && seat.checkpoint != nil {
			seat.checkpoint.state.Store(actor)
		}
	}
	var kickErr error
	if len(frame.KickActors) != 0 {
		operation = "apply world kicks"
		kickErr = r.applyWorldKicks(frame.KickActors)
		ids = slices.DeleteFunc(ids, func(id ActorID) bool { return r.seats[id] == nil })
	}
	if hasEvents && r.observe != nil {
		operation = "observe room events"
		if err := r.observe(batch.forHook(isolateEvents)); err != nil {
			return errors.Join(kickErr, fmt.Errorf("observe events at tick %d: %w", r.tick, err))
		}
	}
	operation = "publish room frame"
	for i, command := range input.Commands {
		code, payload := commandReceipt(frame, i)
		if seat := r.seats[command.Actor]; seat != nil {
			if seat.isDeferred(command.Sequence) {
				continue
			}
			r.resolve(seat, command.Sequence, r.tick, code, payload)
		}
		if observation, ok := actions.pending[actionKey{command.Actor, command.Sequence}]; ok {
			observation.Code, observation.Reply = code, payload
			r.observeAction(ctx, observation)
		}
	}
	for _, rejected := range actions.denied {
		if seat := r.seats[rejected.Caller.Actor]; seat != nil {
			r.resolve(seat, rejected.Sequence, r.tick, rejected.Code, nil)
		}
		r.observeAction(ctx, rejected)
	}
	r.publish(ids, frame)
	r.publishMembership()
	if catalog, ok := r.world.(ChunkWorld); ok {
		operation = "update room chunk activity"
		r.nextChunks = r.chunkActivity.update(r, catalog, ids, frame.Actors)
	}
	operation = "sample room telemetry"
	r.regionTelemetry.sample(r, frame, ids)
	for i, request := range signals {
		request.reply <- frame.SignalResults[i]
	}
	return kickErr
}

func commandReceipt(frame Frame, index int) (wire.ResultCode, []byte) {
	code := wire.ResultCode_RESULT_CODE_REJECTED
	if frame.CommandApplied[index] {
		code = wire.ResultCode_RESULT_CODE_APPLIED
	}
	if len(frame.CommandResponses) != 0 {
		return code, frame.CommandResponses[index]
	}
	return code, nil
}

func (r *Room) accept(s *seat, packet *wire.Packet, input *TickInput, hooks *roomActionTick) {
	switch body := packet.Body.(type) {
	case *wire.Packet_Move:
		move := body.Move
		if move.Epoch == r.epoch && move.Sequence > s.moveSequence &&
			move.X >= -1 && move.X <= 1 && move.Z >= -1 && move.Z <= 1 {
			s.move, s.moveTick, s.moveSequence = Direction{move.X, move.Z}, input.Tick, move.Sequence
			s.proposedPosition = nil
			if point := move.Position; point != nil {
				s.proposedPosition = &SpatialPosition{X: point.X, Y: point.Y, Z: point.Z}
			}
		}
	case *wire.Packet_Action:
		r.acceptAction(s, body.Action, input, hooks)
	case *wire.Packet_Inputs:
		if body.Inputs.Epoch == r.epoch {
			if failure := s.stepInputs.enqueue(s.id, body.Inputs, r.config.InputQueueSize); failure != wire.FailureCode_FAILURE_CODE_UNSPECIFIED {
				s.peer.fail(failure)
			}
		}
	case *wire.Packet_Ping:
		ping := body.Ping
		if ping.Epoch != r.epoch || ping.Nonce == 0 {
			return
		}
		observed := Tick(ping.ObservedSnapshotTick)
		if observed > s.observedSnapshot && observed >= s.baselineTick && observed <= r.tick &&
			(observed == s.baselineTick || observed%Tick(r.config.SnapshotIntervalTicks) == 0) {
			s.observedSnapshot = observed
		}
		if s.lastPing == 0 || r.tick-s.lastPing >= Tick(max(1, r.config.TicksPerSecond/5)) {
			s.lastPing = r.tick
			data := packetBytes(&wire.Packet{Body: &wire.Packet_Pong{Pong: &wire.Pong{
				Epoch: r.epoch, Nonce: ping.Nonce, ServerTick: uint64(r.tick),
			}}})
			s.peer.pong.Store(&datagram{data: data})
			r.pongReplies.Add(1)
		}
	case *wire.Packet_SceneReady:
		ready := body.SceneReady
		if s.welcomed && ready.Epoch == r.epoch && Tick(ready.BaselineTick) == s.baselineTick {
			s.sceneReady = true
		}
	}
}

func (r *Room) acceptAction(s *seat, action *wire.Action, input *TickInput, hooks *roomActionTick) {
	seq := action.Sequence
	if action.Epoch != r.epoch || seq == 0 {
		return
	}
	entry := &s.results[seq%uint64(len(s.results))]
	if seq <= s.actionSeq {
		if s.isDeferred(seq) {
			return
		}
		if entry.Sequence != seq {
			r.sendResult(s, &wire.ActionResult{
				Epoch: r.epoch, Sequence: seq, Tick: uint64(r.tick), Code: wire.ResultCode_RESULT_CODE_ALREADY_PROCESSED,
			})
		} else if entry.Code != wire.ResultCode_RESULT_CODE_UNSPECIFIED {
			r.sendResult(s, entry)
		}
		return
	}
	if seq != s.actionSeq+1 {
		r.sendResult(s, &wire.ActionResult{
			Epoch: r.epoch, Sequence: seq, Tick: uint64(r.tick), Code: wire.ResultCode_RESULT_CODE_OUT_OF_ORDER,
		})
		return
	}
	s.actionSeq = seq
	*entry = wire.ActionResult{Epoch: r.epoch, Sequence: seq}
	issued := Tick(action.IssuedTick)
	switch {
	case action.Kind == 0 || len(action.Payload) > MaxActionPayload ||
		issued > input.Tick && issued-input.Tick > Tick(r.config.MaxActionLeadTicks):
		r.resolve(s, seq, input.Tick, wire.ResultCode_RESULT_CODE_REJECTED, nil)
	case issued < input.Tick && input.Tick-issued > Tick(r.config.MaxActionAgeTicks):
		r.resolve(s, seq, input.Tick, wire.ResultCode_RESULT_CODE_EXPIRED, nil)
	default:
		payload := action.Payload
		var bufferUntil Tick
		if r.actions != nil {
			registration, registered := r.actions[action.Kind]
			caller := RoomMember{Principal: s.principal, Actor: s.id, State: MemberConnected, LinkVersion: s.linkVersion}
			if !registered || !registration.accepts(caller, payload) {
				r.resolve(s, seq, input.Tick, wire.ResultCode_RESULT_CODE_REJECTED, nil)
				return
			}
			if window := r.actionBufferTicks(registration.info.BufferTime); window != 0 {
				bufferUntil = input.Tick + window
			}
			if registration.before != nil || registration.after != nil {
				request := ActionHookRequest{Room: r.name, Epoch: r.epoch, Caller: caller, Tick: input.Tick,
					IssuedTick: issued, Sequence: seq, Kind: action.Kind}
				var allowed bool
				payload, allowed = r.filterAction(hooks, request, payload, registration)
				if !allowed {
					return
				}
			}
		}
		viewTick, view := r.resolveActionView(s, action)
		if view != nil {
			r.viewSamples.Add(1)
		} else if action.View != nil {
			r.viewFallbacks.Add(1)
		}
		input.Commands = append(input.Commands, Command{
			Actor: s.id, Sequence: seq, Kind: action.Kind,
			ViewTick: viewTick, View: view, Payload: payload, BufferUntil: bufferUntil, ControlledActor: ActorID(action.ControlledActorId),
		})
	}
}

func (r *Room) resolveActionView(s *seat, action *wire.Action) (Tick, *RenderView) {
	if action.View == nil {
		return r.tick, nil
	}
	view := &RenderView{FromTick: Tick(action.View.FromTick), ToTick: Tick(action.View.ToTick),
		Fraction: action.View.Fraction, ExtrapolationFraction: action.View.ExtrapolationFraction}
	if !view.valid() || view.FromTick < s.baselineTick || view.ToTick > r.tick ||
		r.tick-view.FromTick > Tick(r.config.RewindTicks) {
		return r.tick, nil
	}
	interval := Tick(r.config.SnapshotIntervalTicks)
	if (view.FromTick != s.baselineTick && view.FromTick%interval != 0) ||
		(view.ToTick != s.baselineTick && view.ToTick%interval != 0) {
		return r.tick, nil
	}
	if view.ExtrapolationFraction > 0 {
		if view.ExtrapolationFraction > r.config.MaxViewExtrapolationTicks*renderFractionScale {
			return r.tick, nil
		}
		available := uint32(min(r.tick-view.ToTick, Tick(r.config.MaxViewExtrapolationTicks))) * renderFractionScale
		view.ExtrapolationFraction = min(view.ExtrapolationFraction, available)
		if view.ExtrapolationFraction == 0 {
			view.FromTick = view.ToTick
		}
		return view.ToTick, view
	}
	return view.FromTick, view
}

func (r *Room) resolve(s *seat, seq uint64, tick Tick, code wire.ResultCode, payload []byte) {
	var result *wire.ActionResult
	if s.actionSeq-seq < uint64(len(s.results)) {
		result = &s.results[seq%uint64(len(s.results))]
	} else {
		result = &wire.ActionResult{}
	}
	*result = wire.ActionResult{Epoch: r.epoch, Sequence: seq, Tick: uint64(tick), Code: code, Payload: payload}
	if r.actionTrace != nil {
		r.traceAction("ruled", s.id, seq, tick, 0, code, r.actionTrace.now())
	}
	r.sendResult(s, result)
}

func (r *Room) sendResult(s *seat, result *wire.ActionResult) {
	if s.peer != nil && s.welcomed {
		data := packetBytes(&wire.Packet{Body: &wire.Packet_Result{Result: result}})
		if r.actionTrace == nil {
			s.peer.sendReliable(data)
			return
		}
		at := r.actionTrace.now()
		stage := "receipt_queued"
		if !s.peer.sendReliable(data) {
			stage = "receipt_queue_rejected"
		}
		r.traceAction(stage, s.id, result.Sequence, Tick(result.Tick), 0, result.Code, at)
	}
}

func (r *Room) publish(ids []ActorID, frame Frame) {
	if r.recordInterval != 0 && r.tick >= r.nextRecordPublish {
		r.recordPublishThrough = r.tick
		r.nextRecordPublish = r.tick + r.recordInterval
	}
	projectRecords := len(r.projectionFields) != 0 && r.recordProjectionDue()
	var spatial *actorInterest
	if idx := r.latest.regions; idx != nil && idx.grid.SpatialActors {
		spatial = &actorInterest{grid: idx.grid}
	}
	filterActors := spatial != nil || r.visible != nil
	areaEvents := hasPositionedEvents(frame.Events)
	targeted := targetedEventMask(frame.Events)
	hasTargeted := targeted != (eventIndexMask{})
	full := actorNeighborhood{states: frame.Actors}
	for _, id := range ids {
		s := r.seats[id]
		if s.peer == nil || s.peer.gone.Load() || s.peer.stop.Load() {
			continue
		}
		var recordsView *recordSelection
		if s.recordTransfer == nil && (!s.welcomed || s.recordsThrough < r.recordPublishThrough) {
			var fits bool
			recordsView, fits = r.recordView(id, frame)
			if !fits {
				s.peer.fail(wire.FailureCode_FAILURE_CODE_RECORD_VIEW_LIMIT)
				continue
			}
		}
		sendSnapshot := !s.welcomed || r.tick%Tick(r.config.SnapshotIntervalTicks) == 0
		sendEvents := s.welcomed && len(frame.Events) != 0
		pendingEvents := len(s.recordEvents.batches) != 0
		var actors []*wire.Actor
		var events eventProjection
		controlled, _ := findControlledActor(frame.Actors, id)
		controlID := uint32(0)
		if controlled.ID != id {
			controlID = uint32(controlled.ID)
		}
		if sendSnapshot || sendEvents || pendingEvents {
			receiver := controlled
			view := &full
			if filterActors {
				view = r.neighborhoodFor(&full, spatial, receiver)
			}
			if sendSnapshot {
				actors = view.wireActors()
			}
			if sendEvents || pendingEvents {
				audience := r.eventAudience(view.states, receiver, filterActors)
				if pendingEvents {
					s.recordEvents.retain(audience)
				}
				if sendEvents {
					var excluded eventIndexMask
					if hasTargeted {
						excluded = excludedEventMask(frame.Events, &targeted, id)
					}
					if !filterActors && areaEvents {
						// A record-only grid has global actors and local events.
						events = r.projectEvents(frame.Events, audience, excluded)
					} else {
						events = view.projectEvents(r, frame.Events, audience, excluded)
					}
				}
			}
		}
		if !s.welcomed {
			records, inline := inlineRecordBaseline(recordsView)
			snapshot := &wire.Snapshot{Epoch: r.epoch, Tick: uint64(r.tick), LastMoveSequence: s.moveSequence,
				LastInputSequence: s.stepInputs.consumed, Actors: actors, ControlledActorId: controlID}
			welcome := &wire.Welcome{
				Version: ProtocolVersion, Room: r.name, ActorId: uint32(s.id), ResumeToken: s.token[:],
				TicksPerSecond: r.config.TicksPerSecond, MoveIntervalTicks: r.config.MoveIntervalTicks,
				SnapshotIntervalTicks: r.config.SnapshotIntervalTicks, RewindTicks: r.config.RewindTicks,
				ActionAgeTicks: r.config.MaxActionAgeTicks, MaxActionLeadTicks: r.config.MaxActionLeadTicks,
				LastActionSequence: s.actionSeq, MaxPendingActions: uint32(r.config.PeerInboxSize - 1), Baseline: snapshot, Records: records,
				InputQueueSize:            uint32(r.config.InputQueueSize),
				MaxViewExtrapolationTicks: &r.config.MaxViewExtrapolationTicks,
				StateContracts:            r.stateContracts,
				RecordBaselinePending:     !inline,
				StateLaneRequiresAck:      s.peer.splitLanes,
			}
			packet := &wire.Packet{Body: &wire.Packet_Welcome{Welcome: welcome}}
			if inline && len(records) > 0 && proto.Size(packet) > MaxPacketBytes {
				inline = false
				welcome.Records, welcome.RecordBaselinePending = nil, true
			}
			if s.peer.splitLanes {
				s.peer.welcome.Store(&welcomeStamp{epoch: snapshot.Epoch, baselineTick: snapshot.Tick})
			}
			queued := s.peer.sendReliable(packetBytes(packet))
			s.welcomed = true
			r.hadLivePlayer = true
			s.baselineTick = r.tick
			s.peer.joined.Store(true)
			if queued {
				s.membershipAdmitted = true
				r.membershipDirty = true
			}
			if queued && r.observeSeats != nil {
				kind := SeatJoined
				if s.lifecycleSequence != 0 {
					kind = SeatResumed
				}
				r.observeSeat(s, r.tick, kind, "")
			}
			if inline {
				s.records = recordsView
				s.recordRevision, s.recordsThrough = r.tick, r.tick
				if len(r.projectionFields) != 0 {
					s.anchorInlineRecords(recordsView, r.tick)
				}
			} else {
				r.publishRecords(s, recordsView)
			}
			continue
		}
		if sendSnapshot {
			s.peer.snapshot.Store(encodeSnapshotBatch(&wire.Snapshot{
				Epoch: r.epoch, Tick: uint64(r.tick), LastMoveSequence: s.moveSequence, Actors: actors,
				LastInputSequence: s.stepInputs.consumed, ControlledActorId: controlID,
			}))
		}
		if events.immediate != nil {
			s.peer.sendReliable(events.immediate)
		}
		budget := r.publishRecords(s, recordsView)
		if len(events.afterRecords.items) != 0 {
			if !s.recordEvents.push(events.afterRecords) {
				s.peer.fail(wire.FailureCode_FAILURE_CODE_OVERLOADED)
				continue
			}
			r.publishRecordEvents(s, budget)
		}
		if events.unreliable != nil {
			s.peer.unreliableEvents.Store(events.unreliable)
		}
		if projectRecords {
			r.publishRecordProjection(s, frame)
		}
	}
}

func encodeActors(states []ActorState) []*wire.Actor {
	actors := make([]*wire.Actor, 0, len(states))
	for _, state := range states {
		actor := &wire.Actor{
			Id: uint32(state.ID), X: state.X, Y: state.Y, Z: state.Z, Space: state.Space, MotionRevision: state.MotionRevision,
			MoveUnitsPerTick: state.MoveUnitsPerTick, Data: state.Data, PredictionOrigin: state.Origin.wire(),
		}
		if len(state.Statuses) > 0 {
			actor.Statuses = make([]*wire.ActorStatus, len(state.Statuses))
			for i, status := range state.Statuses {
				actor.Statuses[i] = &wire.ActorStatus{Id: status.ID, ExpiresAtTick: uint64(status.ExpiresAtTick)}
			}
		}
		actors = append(actors, actor)
	}
	return actors
}
