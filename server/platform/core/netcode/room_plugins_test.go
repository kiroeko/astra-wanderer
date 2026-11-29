package netcode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

type pluginTestTrace struct {
	name       string
	calls      []string
	joins      int
	denyResume atomic.Bool
}

type pluginTestWorld struct {
	World
	close func()
}

func (w pluginTestWorld) Close() error {
	w.close()
	return w.World.Close()
}

func TestRoomPluginsOwnLifecycleAndDependenciesAcrossRooms(t *testing.T) {
	transport := &faultTransport{incoming: make(chan TransportEvent, 32), outgoing: make(chan TransportEvent, 32)}
	config := DefaultServerConfig(nil)
	config.RequireReservations = true
	server, err := NewServer(transport, config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	t.Cleanup(func() { _ = server.Close() })
	traces := make(map[string]*pluginTestTrace)
	var traceMu sync.Mutex // Rooms start concurrently.
	tracePlugin := func(flavor string) *RoomPlugin {
		return &RoomPlugin{Name: "trace", New: func(context RoomPluginContext) (RoomPluginHooks, error) {
			if context.Epoch == 0 || len(context.Dependencies) != 0 {
				return RoomPluginHooks{}, errors.New("invalid factory context")
			}
			trace := &pluginTestTrace{name: flavor, calls: []string{"trace factory"}}
			traceMu.Lock()
			traces[context.Room] = trace
			traceMu.Unlock()
			return RoomPluginHooks{Value: trace, Create: trace.lifecycle("trace create"), Close: trace.lifecycle("trace close")}, nil
		}}
	}
	required := tracePlugin("default")
	a := &RoomPlugin{Name: "a", Dependencies: []*RoomPlugin{required}, New: func(context RoomPluginContext) (RoomPluginHooks, error) {
		trace := context.Dependencies["trace"].(*pluginTestTrace)
		trace.calls = append(trace.calls, "a factory")
		return RoomPluginHooks{
			Create: trace.lifecycle("a create"),
			Authorize: func(peer RoomJoinAttempt) RoomJoinDecision {
				trace.calls = append(trace.calls, "a auth "+peer.Principal)
				return RoomJoinDecision{Allow: peer.Principal != "denied" && (!peer.Resuming || !trace.denyResume.Load())}
			},
			Join: RoomPluginHook[RoomPluginPeer]{Run: func(peer RoomPluginPeer) error {
				trace.joins++
				trace.calls = append(trace.calls, "a join "+peer.Principal)
				return nil
			}},
			Disconnect: trace.peer("a disconnect"), Reconnect: trace.peer("a reconnect"), Leave: trace.peer("a leave"), Close: trace.lifecycle("a close"),
			Actions: []ActionRegistration{{Kind: 7, Validate: func(peer RoomMember, data []byte) bool {
				return peer.Principal == "alice" && len(data) == 1 && int(data[0]) == trace.joins
			}}},
		}, nil
	}}
	b := &RoomPlugin{Name: "b", Dependencies: []*RoomPlugin{required, a}, New: func(context RoomPluginContext) (RoomPluginHooks, error) {
		trace := context.Dependencies["trace"].(*pluginTestTrace)
		trace.calls = append(trace.calls, "b factory")
		create, join := trace.lifecycle("b create"), trace.peer("b join")
		create.Phase, join.Phase = RoomPluginAfter, RoomPluginAfter
		return RoomPluginHooks{
			Create: create, Join: join, Authorize: func(peer RoomJoinAttempt) RoomJoinDecision {
				trace.calls = append(trace.calls, "b auth "+peer.Principal)
				return RoomJoinDecision{Allow: true}
			}, Leave: trace.peer("b leave"), Close: trace.lifecycle("b close"),
		}, nil
	}}
	var journal bytes.Buffer
	options := func(name string, plugins ...*RoomPlugin) RoomOptions {
		record := RoomOptions{Config: DefaultRoomConfig(), Plugins: plugins,
			NewWorld: func(initial []byte) (World, error) {
				traceMu.Lock()
				trace := traces[name]
				traceMu.Unlock()
				trace.calls = append(trace.calls, "world create")
				world, err := makeActionResponseWorld(initial)
				return pluginTestWorld{World: world, close: func() { trace.calls = append(trace.calls, "world close") }}, err
			}}
		if name == "first" {
			record.Record, record.Ruleset = &journal, "plugins/v1"
		}
		return record
	}
	roomErrors := make(chan error, 2)
	add := func(name string, scope RoomOptions) {
		_, err := server.AddRoom(name, scope)
		roomErrors <- err
	}
	go add("first", options("first", b, tracePlugin("configured")))
	go add("second", options("second", b))
	for range 2 {
		if err := <-roomErrors; err != nil {
			t.Fatal(err)
		}
	}
	first, _ := server.Room("first")
	second, _ := server.Room("second")
	go func() { _ = server.Run(ctx) }()
	reserve := func(room *Room, principal string) []byte {
		t.Helper()
		grants, err := room.ReserveSeats(ctx, []Admission{{Principal: principal}}, 0)
		if err != nil {
			t.Fatal(err)
		}
		return grants[0].Ticket[:]
	}
	join := func(id Connection, room *Room, ticket, resume []byte) *wire.Packet {
		t.Helper()
		postPluginJoin(transport, id, room.Name(), ticket, resume)
		return readPluginPacket(t, ctx, transport, id)
	}
	if packet := join(1, first, make([]byte, seatTicketBytes), nil); packet.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_UNAUTHORIZED {
		t.Fatalf("invalid ticket reached a seat: %v", packet)
	}
	denied := reserve(first, "denied")
	for id, code := range []wire.FailureCode{wire.FailureCode_FAILURE_CODE_JOIN_REJECTED, wire.FailureCode_FAILURE_CODE_UNAUTHORIZED} {
		if packet := join(Connection(id+2), first, denied, nil); packet.GetFailure().GetCode() != code {
			t.Fatalf("plugin rejection or reservation consumption failed: %v", packet)
		}
	}
	firstWelcome := join(4, first, reserve(first, "alice"), nil).GetWelcome()
	secondWelcome := join(5, second, reserve(second, "bob"), nil).GetWelcome()
	if firstWelcome.GetActorId() != 1 || secondWelcome.GetActorId() != 1 {
		t.Fatalf("new room membership was rejected or shared: %v %v", firstWelcome, secondWelcome)
	}
	if join(6, second, reserve(second, "alice"), nil).GetWelcome() == nil {
		t.Fatal("second room did not accept a second member")
	}
	post := func(id Connection, room *Room, data []byte) *wire.ActionResult {
		t.Helper()
		tick, _ := room.State()
		transport.incoming <- TransportEvent{Connection: id, Kind: Message, Data: packetBytes(&wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: room.Epoch(), Kind: 7, Sequence: 1, IssuedTick: uint64(tick), Payload: data,
		}}})}
		return readPluginPacket(t, ctx, transport, id).GetResult()
	}
	if result := post(4, first, []byte{1}); result.GetCode() != wire.ResultCode_RESULT_CODE_APPLIED || !bytes.Equal(result.GetPayload(), []byte{1, 1}) {
		t.Fatalf("plugin action did not reach the existing authoritative action path: %v", result)
	}
	if result := post(6, second, []byte{1}); result.GetCode() != wire.ResultCode_RESULT_CODE_REJECTED {
		t.Fatalf("other room reused the first room's plugin state: %v", result)
	}
	traces["first"].denyResume.Store(true)
	if packet := join(7, first, nil, firstWelcome.ResumeToken); packet.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_JOIN_REJECTED || first.Occupancy().Connected != 1 {
		t.Fatalf("rejected resume displaced the old link: %v %+v", packet, first.Occupancy())
	}
	traces["first"].denyResume.Store(false)
	resumed := join(8, first, nil, firstWelcome.ResumeToken).GetWelcome()
	if resumed.GetActorId() != firstWelcome.GetActorId() {
		t.Fatalf("link replacement lost its seat: %v", resumed)
	}
	transport.incoming <- TransportEvent{Connection: 8, Kind: Disconnected}
	waitForRoomCondition(t, func() bool { return first.Occupancy().Reconnecting == 1 }, "retain the disconnected seat")
	if resumed := join(9, first, nil, firstWelcome.ResumeToken).GetWelcome(); resumed.GetActorId() != firstWelcome.GetActorId() {
		t.Fatalf("reconnect lost its seat: %v", resumed)
	}
	if err := first.Leave(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := server.RemoveRoom("first"); err != nil {
		t.Fatal(err)
	}
	if err := server.RemoveRoom("second"); err != nil {
		t.Fatal(err)
	}
	firstTrace, secondTrace := traces["first"], traces["second"]
	if firstTrace == secondTrace || firstTrace.name != "configured" || secondTrace.name != "default" || firstTrace.joins != 1 || secondTrace.joins != 2 {
		t.Fatalf("dependencies were not resolved once per-room: %+v %+v", firstTrace, secondTrace)
	}
	want := []string{"trace factory", "a factory", "b factory", "trace create", "a create", "world create", "b create",
		"a auth denied", "a auth alice", "b auth alice", "a join alice", "b join alice/0", "a auth alice",
		"a auth alice", "b auth alice", "a disconnect alice/2", "a reconnect alice/0", "a disconnect alice/1",
		"a auth alice", "b auth alice", "a reconnect alice/0", "b leave alice/3", "a leave alice/3", "world close", "b close", "a close", "trace close"}
	if !slices.Equal(firstTrace.calls, want) {
		t.Fatalf("room callbacks:\n got  %q\n want %q", firstTrace.calls, want)
	}
	if !slices.Contains(secondTrace.calls, "a leave bob/5") || !slices.Contains(secondTrace.calls, "a leave alice/5") {
		t.Fatalf("closing a room missed its remaining memberships: %q", secondTrace.calls)
	}
	if tick, err := Replay(bytes.NewReader(journal.Bytes()), makeActionResponseWorld, nil); err != nil || tick != first.tick {
		t.Fatalf("recorded actions should replay with just the World factory: %d %v", tick, err)
	}
}

func (t *pluginTestTrace) lifecycle(text string) RoomPluginHook[RoomPluginLifecycle] {
	return RoomPluginHook[RoomPluginLifecycle]{Run: func(RoomPluginLifecycle) error {
		t.calls = append(t.calls, text)
		return nil
	}}
}

func (t *pluginTestTrace) peer(text string) RoomPluginHook[RoomPluginPeer] {
	return RoomPluginHook[RoomPluginPeer]{Run: func(peer RoomPluginPeer) error {
		t.calls = append(t.calls, fmt.Sprintf("%s %s/%d", text, peer.Principal, peer.Departure))
		return nil
	}}
}

func postPluginJoin(transport *faultTransport, id Connection, room string, ticket, resume []byte) {
	transport.incoming <- TransportEvent{Connection: id, Kind: Connected}
	transport.incoming <- TransportEvent{Connection: id, Kind: Message, Data: packetBytes(&wire.Packet{
		Body: &wire.Packet_Join{Join: &wire.Join{Version: ProtocolVersion, Room: room, Ticket: ticket, ResumeToken: resume}},
	})}
}

func readPluginPacket(t *testing.T, ctx context.Context, transport *faultTransport, id Connection) *wire.Packet {
	t.Helper()
	select {
	case event := <-transport.outgoing:
		var packet wire.Packet
		if err := proto.Unmarshal(event.Data, &packet); err != nil || id != event.Connection {
			t.Fatalf("unexpected reliable packet for %d: %d %v %v", id, event.Connection, &packet, err)
		}
		return &packet
	case <-ctx.Done():
		t.Fatalf("did not receive a reliable packet for %d: %v", id, ctx.Err())
		return nil
	}
}

func TestRoomPluginsRejectInvalidGraphsAndConflictingActions(t *testing.T) {
	var calls []string
	def := func(name string, kind uint32, dependencies ...*RoomPlugin) *RoomPlugin {
		return &RoomPlugin{Name: name, Dependencies: dependencies, New: func(RoomPluginContext) (RoomPluginHooks, error) {
			calls = append(calls, "new "+name)
			hooks := RoomPluginHooks{Close: RoomPluginHook[RoomPluginLifecycle]{Run: func(RoomPluginLifecycle) error {
				calls = append(calls, "close "+name)
				return nil
			}}}
			if kind != 0 {
				hooks.Actions = []ActionRegistration{{Kind: kind, Validate: func(RoomMember, []byte) bool { return true }}}
			}
			return hooks, nil
		}}
	}
	base := def("base", 7)
	other := def("other", 7)
	cycleA := def("cycle-a", 0)
	cycleB := def("cycle-b", 0, cycleA)
	cycleA.Dependencies = []*RoomPlugin{cycleB}
	for _, test := range []struct {
		name   string
		error  string
		config []*RoomPlugin
		calls  []string
	}{
		{"cycle", "cycle-a -> cycle-b -> cycle-a", []*RoomPlugin{cycleA, cycleB}, nil},
		{"duplicate definition", `duplicate room plugin "base"`, []*RoomPlugin{base, base}, nil},
		{"invalid dependency", "invalid room plugin dependency", []*RoomPlugin{def("nil", 0, nil)}, nil},
		{"ambiguous dependency", `conflicting definitions for room plugin dependency "base"`, []*RoomPlugin{def("a", 0, base), def("b", 0, def("base", 0))}, nil},
		{"conflicting action", "duplicate room action registration 7", []*RoomPlugin{base, other}, []string{"new base", "new other", "close other", "close base"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls = nil
			room, err := newRoom("invalid", RoomOptions{Config: DefaultRoomConfig(), Plugins: test.config, NewWorld: func([]byte) (World, error) {
				t.Fatal("world started with invalid plugin options")
				return nil, nil
			}})
			if room != nil || err == nil || !strings.Contains(err.Error(), test.error) || !slices.Equal(calls, test.calls) {
				t.Fatalf("got room=%v err=%v calls=%v, want %q and %v", room, err, calls, test.error, test.calls)
			}
		})
	}
	calls = nil
	if _, err := newRoom("invalid", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld, Plugins: []*RoomPlugin{base},
		Actions: []ActionRegistration{{Kind: 7, Validate: func(RoomMember, []byte) bool { return true }}}}); err == nil || !slices.Equal(calls, []string{"new base", "close base"}) {
		t.Fatalf("mode/plugin action conflict or cleanup was missed: %v %v", err, calls)
	}
}

func TestRoomPluginFailureCleansUpEveryInstanceAndKeepsOtherRoomsRunning(t *testing.T) {
	server, transport := serverForRoomFaults(t)
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	primary := errors.New("join panicked")
	cleanup := errors.New("close panicked")
	var calls []string
	closeHook := func(name string, phase RoomPluginPhase, failure error) RoomPluginHook[RoomPluginLifecycle] {
		return RoomPluginHook[RoomPluginLifecycle]{Phase: phase, Run: func(event RoomPluginLifecycle) error {
			calls = append(calls, "close "+name)
			if !errors.Is(event.Err, primary) {
				return errors.New("missing cause of shutdown")
			}
			if failure != nil {
				panic(failure)
			}
			return nil
		}}
	}
	first := &RoomPlugin{Name: "first", New: func(RoomPluginContext) (RoomPluginHooks, error) {
		return RoomPluginHooks{
			Join: RoomPluginHook[RoomPluginPeer]{Run: func(RoomPluginPeer) error {
				calls = append(calls, "first join")
				panic(primary)
			}},
			Close: closeHook("first", RoomPluginBefore, nil),
		}, nil
	}}
	second := &RoomPlugin{Name: "second", New: func(RoomPluginContext) (RoomPluginHooks, error) {
		return RoomPluginHooks{
			Join: RoomPluginHook[RoomPluginPeer]{Run: func(RoomPluginPeer) error {
				calls = append(calls, "second join")
				return nil
			}},
			Close: closeHook("second", RoomPluginBefore, cleanup),
		}, nil
	}}
	third := &RoomPlugin{Name: "third", New: func(RoomPluginContext) (RoomPluginHooks, error) {
		return RoomPluginHooks{Close: closeHook("third", RoomPluginAfter, nil)}, nil
	}}
	broken, err := server.AddRoom("broken-plugin", RoomOptions{Config: DefaultRoomConfig(), Plugins: []*RoomPlugin{first, second, third},
		NewWorld: func(initial []byte) (World, error) {
			world, err := makeTestWorld(initial)
			return pluginTestWorld{World: world, close: func() { calls = append(calls, "world close") }}, err
		}})
	if err != nil {
		t.Fatal(err)
	}
	healthy, err := server.AddRoom("healthy-plugin", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Run(ctx) }()
	postPluginJoin(transport, 1, broken.Name(), []byte("alice"), nil)
	if packet := readPluginPacket(t, ctx, transport, 1); packet.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_ROOM_FAILED {
		t.Fatalf("peer saw partial join or diagnostic content: %v", packet)
	}
	if err := server.RemoveRoom(broken.Name()); !errors.Is(err, primary) || !errors.Is(err, cleanup) {
		t.Fatalf("room lost its causes: %v", err)
	}
	expectRoomPanic(t, broken.Err(), `room plugin "first" join`, primary)
	if !slices.Equal(calls, []string{"first join", "close second", "close first", "world close", "close third"}) {
		t.Fatalf("room continued a failed join or skipped teardown: %v", calls)
	}
	postPluginJoin(transport, 2, healthy.Name(), []byte("alice"), nil)
	if packet := readPluginPacket(t, ctx, transport, 2); packet.GetWelcome() == nil {
		t.Fatalf("healthy room stopped processing after plugin failure: %v", packet)
	}
	if _, err := server.AddRoom(broken.Name(), RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld}); err != nil {
		t.Fatalf("room name not reusable after teardown: %v", err)
	}
}

func TestRoomPluginCleanupOnFailedFactoryAndExpiredMembership(t *testing.T) {
	var calls []string
	cause := errors.New("plugin needs configuration")
	base := &RoomPlugin{Name: "base", New: func(RoomPluginContext) (RoomPluginHooks, error) {
		return RoomPluginHooks{Close: RoomPluginHook[RoomPluginLifecycle]{Run: func(RoomPluginLifecycle) error {
			calls = append(calls, "base close")
			return nil
		}}}, nil
	}}
	bad := &RoomPlugin{Name: "bad", Dependencies: []*RoomPlugin{base}, New: func(RoomPluginContext) (RoomPluginHooks, error) {
		return RoomPluginHooks{Close: RoomPluginHook[RoomPluginLifecycle]{Run: func(RoomPluginLifecycle) error {
			calls = append(calls, "bad close")
			return nil
		}}}, cause
	}}
	if room, err := newRoom("not-created", RoomOptions{Config: DefaultRoomConfig(), Plugins: []*RoomPlugin{bad}, NewWorld: makeTestWorld}); room != nil ||
		!errors.Is(err, cause) || !slices.Equal(calls, []string{"bad close", "base close"}) {
		t.Fatalf("partial factory failure did not unwind room resources once: %v %v %v", room, err, calls)
	}
	var departures []RoomPluginDeparture
	tracker := &RoomPlugin{Name: "tracker", New: func(RoomPluginContext) (RoomPluginHooks, error) {
		record := RoomPluginHook[RoomPluginPeer]{Run: func(peer RoomPluginPeer) error {
			departures = append(departures, peer.Departure)
			return nil
		}}
		return RoomPluginHooks{Disconnect: record, Leave: record}, nil
	}}
	config := DefaultRoomConfig()
	config.ResumeTicks = 2
	room, err := newRoom("expires", RoomOptions{Config: config, Plugins: []*RoomPlugin{tracker}, NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	peer, welcome := joinTest(t, room, 1, "alice", nil)
	peer.gone.Store(true)
	advanceTest(t, room, 3)
	late := newPeer(2, config.ReliableQueueSize)
	enqueue(t, room, late, "", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{Room: room.Name(), ResumeToken: welcome.ResumeToken}}})
	advanceTest(t, room, 1)
	if packet := recvTest(t, late); packet.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED {
		t.Fatalf("expired room membership still held its credentials: %v", packet)
	}
	room.finish(nil)
	if !slices.Equal(departures, []RoomPluginDeparture{RoomPluginLinkLost, RoomPluginResumeExpired}) {
		t.Fatalf("expiry did not terminate its membership exactly once: %v", departures)
	}
}
