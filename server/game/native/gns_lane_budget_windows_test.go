//go:build windows && amd64

package native

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

const (
	laneBudgetRoom       = "lane-budget"
	laneBudgetAction     = 64
	laneBudgetEffect     = 88
	laneBudgetRecords    = 72
	laneBudgetDirty      = 2
	laneBudgetRecordSize = 900
	laneBudgetWelcomeLen = 750
	laneBudgetBulkLen    = 1050
	laneBudgetSamples    = 36
	laneBudgetAttempts   = 4
)

type laneBudgetWorld struct {
	actors  map[netcode.ActorID]netcode.ActorState
	records []netcode.RoomRecord
	marker  byte
}

func (*laneBudgetWorld) TickRate() uint32 { return 60 }
func (*laneBudgetWorld) Close() error     { return nil }

func (w *laneBudgetWorld) setMarker(marker byte) {
	w.marker = marker
	w.records = make([]netcode.RoomRecord, laneBudgetRecords)
	for i := range w.records {
		data := make([]byte, laneBudgetRecordSize)
		data[0], data[len(data)-1] = laneBudgetRecordMarker(i, marker), byte(i)
		w.records[i] = netcode.RoomRecord{Collection: "fixture", ID: strconv.Itoa(i), Data: data}
	}
}

func laneBudgetRecordMarker(id int, revision byte) byte {
	if id < laneBudgetDirty {
		return revision
	}
	return 1
}

func (w *laneBudgetWorld) InitialFrame() (netcode.Frame, error) {
	w.setMarker(1)
	return netcode.Frame{Records: w.records}, nil
}

func (w *laneBudgetWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	for _, seat := range input.Seats {
		if !seat.Join {
			delete(w.actors, seat.Actor)
			continue
		}
		var data []byte
		if seat.Initial[0] == 0 {
			// One large encrypted Welcome datagram can be distinguished from
			// GNS handshake/ACK traffic by size, without inspecting payloads.
			data = make([]byte, 896)
		}
		w.actors[seat.Actor] = netcode.ActorState{ID: seat.Actor, X: int32(seat.Initial[0]), Data: data}
	}
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands))}
	for _, player := range input.Players {
		frame.Actors = append(frame.Actors, w.actors[player.Actor])
	}
	for i, command := range input.Commands {
		if command.Kind != laneBudgetAction {
			continue
		}
		switch {
		case command.Payload[0] == 0: // Timed action with only its small receipt.
			frame.CommandApplied[i] = true
		case command.Payload[0] == 1:
			w.setMarker(w.marker + 1)
			frame.Events = append(frame.Events, netcode.WorldEvent{
				Kind: laneBudgetEffect, AfterRecords: true, Value: int32(w.marker),
			})
			frame.CommandApplied[i] = true
		}
	}
	frame.Records = w.records
	return frame, nil
}

type laneBudgetLink struct {
	*gns.Endpoint
	relay            *degradedLink
	shareNativeLane  bool
	weak             netcode.Connection
	weakWelcomes     atomic.Int32
	weakPages        atomic.Int32
	weakBulkAccepted atomic.Uint32
}

func (l *laneBudgetLink) Send(connection netcode.Connection, data []byte, delivery netcode.Delivery) (bool, error) {
	return l.SendLane(connection, data, delivery, netcode.ControlLane)
}

func (l *laneBudgetLink) SendLane(connection netcode.Connection, data []byte, delivery netcode.Delivery, lane uint8) (bool, error) {
	var packet wire.Packet
	if err := proto.Unmarshal(data, &packet); err != nil {
		return false, err
	}
	welcome := packet.GetWelcome()
	if welcome != nil {
		for _, actor := range welcome.GetBaseline().GetActors() {
			if actor.Id == welcome.ActorId && actor.X == 0 {
				l.weak = connection
				l.relay.DropNextWideData(laneBudgetWelcomeLen)
				break
			}
		}
	}
	state := packet.GetRecords()
	bulk := connection == l.weak && l.weakWelcomes.Load() == 1 && state != nil && len(state.Upserts) != 0 && state.Upserts[0].Data[0] > 1
	if bulk {
		if lane != netcode.StateLane {
			return false, fmt.Errorf("bulk record assigned to lane %d", lane)
		}
		l.relay.DropNextWideData(laneBudgetBulkLen)
	}
	nativeLane := lane
	// Keep all room logic and byte budgets identical for the one-lane control
	// experiment. Change only the lane supplied to the native sender.
	if l.shareNativeLane {
		nativeLane = netcode.ControlLane
	}
	accepted, err := l.Endpoint.SendLane(connection, data, delivery, nativeLane)
	if accepted && connection == l.weak {
		if welcome != nil {
			l.weakWelcomes.Add(1)
		}
		if state != nil {
			l.weakPages.Add(1)
		}
		if bulk {
			l.weakBulkAccepted.Add(1)
		}
	}
	return accepted, err
}

type laneBudgetClient struct {
	endpoint     *gns.Endpoint
	connection   netcode.Connection
	ticket       []byte
	resume       []byte
	welcome      *wire.Welcome
	latestTick   uint64
	recordTick   uint64
	recordMarker byte
	recordOrder  uint64
	recordParts  int
	stagedTick   uint64
	stagedCount  int
	staged       [laneBudgetRecords]bool
	stagedMarker byte
	effectMarker byte
	nextSequence uint64
	sent         map[uint64]time.Time
	receipts     map[uint64]time.Duration
	receiptOrder map[uint64]uint64
	received     uint64
}

func newLaneBudgetClient(t *testing.T, sockets *gns.Library, address string, ticket, resume []byte) *laneBudgetClient {
	t.Helper()
	ep, connection, err := sockets.Dial(address, true)
	if err != nil {
		t.Fatal(err)
	}
	c := &laneBudgetClient{endpoint: ep, connection: connection, ticket: ticket, resume: resume,
		sent: make(map[uint64]time.Time), receipts: make(map[uint64]time.Duration), receiptOrder: make(map[uint64]uint64)}
	t.Cleanup(func() { _ = c.endpoint.Close() })
	return c
}

func (c *laneBudgetClient) pump(t *testing.T) {
	t.Helper()
	if err := c.endpoint.Pump(); err != nil {
		t.Fatal(err)
	}
	for {
		event, found, err := c.endpoint.Read()
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return
		}
		switch event.Kind {
		case netcode.Connected:
			sendUDP(t, c.endpoint, c.connection, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
				Version: netcode.ProtocolVersion, Room: laneBudgetRoom, Ticket: c.ticket, ResumeToken: c.resume,
			}}})
		case netcode.Message:
			var packet wire.Packet
			if err := proto.Unmarshal(event.Data, &packet); err != nil {
				t.Fatal(err)
			}
			c.receive(t, &packet)
		case netcode.Disconnected:
			t.Fatalf("GNS seat disconnected: %d", event.Reason)
		}
	}
}

func (c *laneBudgetClient) receive(t *testing.T, packet *wire.Packet) {
	t.Helper()
	c.received++
	if failure := packet.GetFailure(); failure != nil {
		t.Fatalf("GNS seat failed: %s", failure)
	}
	if welcome := packet.GetWelcome(); welcome != nil {
		if c.welcome != nil || !welcome.GetRecordBaselinePending() || !welcome.GetStateLaneRequiresAck() ||
			welcome.GetBaseline().GetEpoch() == 0 || len(welcome.GetResumeToken()) == 0 {
			t.Fatalf("invalid two-lane Welcome: %v", welcome)
		}
		c.welcome = welcome
		c.latestTick = welcome.Baseline.Tick
		return
	}
	if c.welcome == nil {
		if packet.GetRecords() != nil {
			t.Fatal("reliable record page reached the client before Welcome")
		}
		return
	}
	epoch := c.welcome.Baseline.Epoch
	if state := packet.GetRecords(); state != nil {
		if state.Epoch != epoch {
			t.Fatalf("wrong epoch for record page: %d", state.Epoch)
		}
		c.receiveRecordPage(t, state)
	}
	if snapshot := packet.GetSnapshot(); snapshot != nil && snapshot.Epoch == epoch {
		c.latestTick = max(c.latestTick, snapshot.Tick)
	}
	if result := packet.GetResult(); result != nil {
		start, found := c.sent[result.Sequence]
		if result.Epoch != epoch || result.GetCode() != wire.ResultCode_RESULT_CODE_APPLIED || !found {
			t.Fatalf("unexpected action receipt: %s", result)
		}
		if _, duplicate := c.receipts[result.Sequence]; !duplicate {
			c.receipts[result.Sequence] = time.Since(start)
			c.receiptOrder[result.Sequence] = c.received
		}
	}
	if events := packet.GetEvents(); events != nil {
		for _, notice := range events.Items {
			if notice.Kind != laneBudgetEffect {
				continue
			}
			if events.AfterRecordsTick == nil || events.GetAfterRecordsTick() > c.recordTick ||
				notice.Value != int32(c.recordMarker) || c.effectMarker == c.recordMarker {
				t.Fatalf("dependent event preceded its state or repeated: event %v, applied tick %d, marker %d", events, c.recordTick, c.recordMarker)
			}
			c.effectMarker = c.recordMarker
		}
	}
}

func (c *laneBudgetClient) receiveRecordPage(t *testing.T, state *wire.RecordPatch) {
	t.Helper()
	if len(state.Removed) != 0 || len(state.Upserts) == 0 {
		t.Fatalf("unexpected empty or removal-only fixture page: %s", state)
	}
	if c.recordParts == 0 {
		c.stagedTick, c.stagedCount = state.Tick, 0
		c.stagedMarker = state.Upserts[0].Data[0]
		clear(c.staged[:])
	}
	if state.Tick != c.stagedTick || state.PartIndex != uint32(c.recordParts) || c.recordTick != 0 && state.Tick <= c.recordTick {
		t.Fatalf("state page broke atomic sequence: tick=%d part=%d, pending tick=%d parts=%d committed=%d",
			state.Tick, state.PartIndex, c.stagedTick, c.recordParts, c.recordTick)
	}
	for _, item := range state.Upserts {
		id, err := strconv.Atoi(item.GetKey().GetId())
		if err != nil || id < 0 || id >= len(c.staged) || c.staged[id] || item.GetKey().GetCollection() != "fixture" ||
			len(item.Data) != laneBudgetRecordSize || item.Data[0] != laneBudgetRecordMarker(id, c.stagedMarker) || item.Data[len(item.Data)-1] != byte(id) {
			t.Fatalf("invalid state item %d, size %d", id, len(item.Data))
		}
		c.staged[id] = true
		c.stagedCount++
	}
	c.recordParts++
	if state.MoreParts {
		return
	}
	if c.recordTick == 0 {
		if c.stagedCount != len(c.staged) || c.recordParts < 2 {
			t.Fatalf("committed baseline contained %d/%d entries in %d parts", c.stagedCount, len(c.staged), c.recordParts)
		}
	} else if c.stagedCount != laneBudgetDirty || c.recordParts != 1 || c.stagedMarker != c.recordMarker+1 {
		t.Fatalf("committed update contained %d/%d entries in %d parts, marker %d", c.stagedCount, laneBudgetDirty, c.recordParts, c.stagedMarker)
	}
	c.recordTick, c.recordMarker, c.recordParts = state.Tick, c.stagedMarker, 0
	c.recordOrder = c.received
}

func (c *laneBudgetClient) acknowledgeWelcome(t *testing.T, welcome *wire.Welcome) {
	t.Helper()
	baseline := welcome.Baseline
	sendUDP(t, c.endpoint, c.connection, &wire.Packet{Body: &wire.Packet_WelcomeAck{WelcomeAck: &wire.WelcomeAck{
		Epoch: baseline.Epoch, BaselineTick: baseline.Tick,
	}}})
}

func (c *laneBudgetClient) action(t *testing.T, value byte) uint64 {
	t.Helper()
	c.nextSequence++
	sequence := c.nextSequence
	c.sent[sequence] = time.Now()
	sendUDP(t, c.endpoint, c.connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: c.welcome.Baseline.Epoch, Sequence: sequence, Kind: laneBudgetAction, IssuedTick: c.latestTick, Payload: []byte{value},
	}}})
	return sequence
}

func TestNativeGNSLanesIsolateStateRetransmission(t *testing.T) {
	for _, share := range []bool{false, true} {
		name := "split"
		if share {
			name = "shared-lane-control"
		}
		t.Run(name, func(t *testing.T) {
			testLaneBudget(t, share)
		})
	}
}

func testLaneBudget(t *testing.T, share bool) {
	t.Helper()
	sockets := testSockets(t)
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		if len(ticket) != 1 || ticket[0] > 1 {
			return netcode.Admission{}, fmt.Errorf("unknown lane fixture seat")
		}
		return netcode.Admission{Principal: strconv.Itoa(int(ticket[0])), ActorData: ticket}, nil
	})
	config.SplitReliableLanes = true
	config.SendBudget = netcode.DefaultSendBudgetConfig()
	config.SendBudget.StateBytesPerSecond = 96 << 10
	endpoint, err := sockets.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	target := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), endpoint.Port())
	relay := newDegradedLink(t, target)
	link := &laneBudgetLink{Endpoint: endpoint, relay: relay, shareNativeLane: share}
	server, err := netcode.NewServer(link, config)
	if err != nil {
		endpoint.Close()
		t.Fatal(err)
	}
	defer server.Close()
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers = 2
	roomConfig.SnapshotIntervalTicks = 12
	room, err := server.AddRoom(laneBudgetRoom, netcode.RoomOptions{
		Config: roomConfig, Actions: []netcode.ActionRegistration{{Kind: laneBudgetAction, PayloadBytes: []int{1}}},
		NewWorld: func([]byte) (netcode.World, error) {
			return &laneBudgetWorld{actors: make(map[netcode.ActorID]netcode.ActorState)}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-run; err != nil {
			t.Errorf("run server: %v", err)
		}
		if err := room.Err(); err != nil {
			t.Errorf("room failed: %v", err)
		}
	}()
	weak := newLaneBudgetClient(t, sockets, relay.Address(), []byte{0}, nil)
	var healthy *laneBudgetClient
	pump := func() {
		t.Helper()
		weak.pump(t)
		if healthy != nil {
			healthy.pump(t)
		}
		time.Sleep(time.Millisecond)
	}
	wait := func(description string, predicate func() bool) {
		t.Helper()
		for ctx.Err() == nil {
			pump()
			if predicate() {
				return
			}
		}
		t.Fatalf("waiting for %s: %v, weak revision %d, relay stats %+v",
			description, ctx.Err(), weak.recordTick, relay.Stats())
	}
	pumpFor := func(duration time.Duration) {
		for until := time.Now().Add(duration); ctx.Err() == nil && time.Now().Before(until); {
			pump()
		}
	}
	wait("raw loss before delivery of the first Welcome", func() bool {
		return relay.Stats().SizeFilteredPackets != 0
	})
	if weak.welcome != nil || link.weakWelcomes.Load() != 1 {
		t.Fatal("the fixture did not discard a datagram from the already submitted Welcome")
	}
	healthy = newLaneBudgetClient(t, sockets, target.String(), []byte{1}, nil)
	wait("Welcome for both seats after an encrypted downlink loss", func() bool {
		return weak.welcome != nil && healthy.welcome != nil
	})
	if relay.Stats().SizeFilteredPackets != 1 || link.weakWelcomes.Load() != 1 {
		t.Fatalf("lost-Welcome setup did not discard exactly one datagram: %+v", relay.Stats())
	}
	healthy.acknowledgeWelcome(t, healthy.welcome)
	wait("healthy baseline while the weak seat awaits its acknowledgment", func() bool { return healthy.recordMarker == 1 })
	if link.weakPages.Load() != 0 || weak.recordTick != 0 {
		t.Fatal("weak seat received a state page without confirming this Welcome")
	}
	weak.acknowledgeWelcome(t, weak.welcome)
	wait("complete atomic baseline for the weak seat", func() bool { return weak.recordMarker == 1 })

	probeHealthy := func() []time.Duration {
		t.Helper()
		const batchSize = 6
		sequences := make([]uint64, 0, laneBudgetSamples)
		for range laneBudgetSamples / batchSize {
			for range batchSize {
				sequences = append(sequences, healthy.action(t, 0))
			}
			pumpFor(5 * time.Millisecond)
		}
		samples := make([]time.Duration, 0, len(sequences))
		for _, sequence := range sequences {
			wait("healthy action receipt", func() bool { return healthy.receipts[sequence] != 0 })
			samples = append(samples, healthy.receipts[sequence])
		}
		return samples
	}
	cleanHealthy := probeHealthy()
	cleanP99 := laneBudgetP99(cleanHealthy)
	overtakes := 0
	// On a local link a missing physical datagram can already have been
	// retransmitted by the time a new command is answered. Exercise several
	// separate losses so the assertion measures ordering when they overlap.
	for attempt := range laneBudgetAttempts {
		marker := weak.recordMarker + 1
		beforeBulk := relay.Stats()
		trigger := healthy.action(t, 1)
		wait("a GNS-accepted state page and actual bulk UDP loss", func() bool {
			return link.weakBulkAccepted.Load() == uint32(attempt+1) && relay.Stats().SizeFilteredPackets > beforeBulk.SizeFilteredPackets
		})
		control := weak.action(t, 0)
		impairedHealthy := probeHealthy()
		wait("state retransmit, effect and action all eventually complete", func() bool {
			return healthy.receipts[trigger] != 0 && weak.receipts[control] != 0 && weak.effectMarker == marker && healthy.effectMarker == marker
		})
		early := weak.receiptOrder[control] < weak.recordOrder
		if early {
			overtakes++
		}
		impairedP99 := laneBudgetP99(impairedHealthy)
		if impairedP99 > max(175*time.Millisecond, cleanP99+100*time.Millisecond) {
			t.Fatalf("healthy seat P99 changed materially during weak-seat retransmits: clean %v impaired %v", cleanP99, impairedP99)
		}
		afterBulk := relay.Stats()
		if afterBulk.SizeFilteredPackets != beforeBulk.SizeFilteredPackets+1 {
			t.Fatalf("expected one selected gameplay datagram loss: before %+v, after %+v", beforeBulk, afterBulk)
		}
		t.Logf("Dropped one %d-byte UDP datagram after GNS accepted state; weak action %v (before state recovery %t), healthy action p99 clear %v impaired %v (%d samples each)",
			afterBulk.SizeFilteredBytes-beforeBulk.SizeFilteredBytes, weak.receipts[control], early, cleanP99, impairedP99, len(cleanHealthy))
	}
	if (overtakes == 0) != share {
		t.Fatalf("weak seat acknowledgments overtook %d/%d retransmissions with a shared native lane=%t", overtakes, laneBudgetAttempts, share)
	}

	first := weak.welcome
	lastMarker := weak.recordMarker
	previousPages, previousDrops := link.weakPages.Load(), relay.Stats().SizeFilteredPackets
	// A new localhost UDP source is admitted only in the relay's rebind
	// interval. The server reconnects the original room seat with its token.
	relay.SetMode(degradedLinkBlackout)
	weak.endpoint.Disconnect(weak.connection, false)
	_ = weak.endpoint.Close()
	relay.SetMode(degradedLinkClean)
	weak = newLaneBudgetClient(t, sockets, relay.Address(), nil, first.ResumeToken)
	wait("raw loss before delivery of the resumed Welcome", func() bool {
		return relay.Stats().SizeFilteredPackets > previousDrops
	})
	if weak.welcome != nil || link.weakWelcomes.Load() != 2 {
		t.Fatal("the fixture did not discard a datagram from the resumed Welcome")
	}
	wait("lost Welcome retransmission for the same logical seat", func() bool { return weak.welcome != nil })
	if weak.welcome.ActorId != first.ActorId || weak.welcome.Baseline.Epoch != first.Baseline.Epoch ||
		weak.welcome.Baseline.Tick <= first.Baseline.Tick || relay.Stats().SizeFilteredPackets <= previousDrops {
		t.Fatalf("same-seat resume did not create a fresh Welcome fence: %+v, relay=%+v", weak.welcome, relay.Stats())
	}
	weak.acknowledgeWelcome(t, first)
	pumpFor(80 * time.Millisecond)
	if link.weakPages.Load() != previousPages || weak.recordTick != 0 {
		t.Fatal("an old baseline acknowledgment released state on the replacement connection")
	}
	weak.acknowledgeWelcome(t, weak.welcome)
	wait("complete resumed state after the new acknowledgment", func() bool { return weak.recordMarker == lastMarker })
	if weak.effectMarker != 0 {
		t.Fatal("an old record-dependent event was replayed on resumed state")
	}
	if metrics := server.SendMetrics(); metrics.StateBudgetWaits == 0 || metrics.ControlBytes == 0 ||
		metrics.StateBytes == 0 || metrics.WelcomeAcks != 3 {
		t.Fatalf("send budget and admission fence were not exercised: %+v", metrics)
	}
}

func laneBudgetP99(samples []time.Duration) time.Duration {
	ordered := slices.Clone(samples)
	slices.Sort(ordered)
	return ordered[(len(ordered)*99+99)/100-1]
}
