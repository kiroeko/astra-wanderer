package netcode

import (
	"bytes"
	"errors"
	"slices"
	"testing"
)

func BenchmarkTargetedEventPublication(b *testing.B) {
	for _, pattern := range []string{"broadcast", "two-groups", "per-seat"} {
		b.Run(pattern, func(b *testing.B) {
			const seats = 8
			ids := make([]ActorID, seats)
			peers := make([]*peer, seats)
			world := &recordEventWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)},
				positions: make(map[ActorID]int32)}
			room, err := newRoom("bench-targeted", RoomOptions{Config: DefaultRoomConfig(),
				NewWorld: func([]byte) (World, error) { return world, nil }})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { room.finish(nil) })
			frame := Frame{Actors: make([]ActorState, seats), Events: make([]WorldEvent, seats)}
			for i := range seats {
				id := ActorID(i + 1)
				ids[i] = id
				world.positions[id] = 1
				peers[i], _ = joinTest(b, room, Connection(i+1), string(rune('a'+i)), nil)
				frame.Actors[i] = ActorState{ID: id, X: 1}
				frame.Events[i] = WorldEvent{Kind: 5, Payload: bytes.Repeat([]byte{5}, 128)}
			}
			for i := range frame.Events {
				switch pattern {
				case "two-groups":
					start := i / (seats / 2) * (seats / 2)
					frame.Events[i].Recipients = &EventRecipients{Only: ids[start : start+seats/2]}
				case "per-seat":
					frame.Events[i].Recipients = &EventRecipients{Only: []ActorID{ids[i]}}
				}
			}
			frame, err = normalizeFrame(frame, TickInput{Tick: room.tick}, room.config)
			if err != nil {
				b.Fatal(err)
			}
			var sentBytes uint64
			b.ReportAllocs()
			for b.Loop() {
				room.tick++
				room.publish(ids, frame)
				for _, p := range peers {
					select {
					case data := <-p.reliable:
						sentBytes += uint64(len(data))
					default:
						b.Fatal("fixture did not send one event batch per seat")
					}
				}
			}
			b.ReportMetric(float64(sentBytes)/float64(b.N), "event-B/tick")
		})
	}
}

func expectDirectedEvents(t *testing.T, p *peer, tick, revision uint64, events []WorldEvent, indices ...int) {
	t.Helper()
	if len(indices) == 0 {
		if p.queuedReliable() != 0 {
			t.Fatalf("connection %d received an unexpected packet: %v", p.id, recvTest(t, p))
		}
		return
	}
	batch := recvTest(t, p).GetEvents()
	if batch == nil || batch.Tick != tick || len(batch.Items) != len(indices) ||
		(batch.AfterRecordsTick != nil) != (revision != 0) || batch.GetAfterRecordsTick() != revision {
		t.Fatalf("connection %d received an unexpected event batch: %v", p.id, batch)
	}
	for i, idx := range indices {
		want, got := events[idx], batch.Items[i]
		if got.Index != uint32(idx) || got.Kind != want.Kind || got.Source != uint32(want.Source) ||
			got.Target != uint32(want.Target) || got.Value != want.Value || !bytes.Equal(got.Payload, want.Payload) {
			t.Fatalf("connection %d received an unexpected event for frame index %d: %v", p.id, idx, got)
		}
	}
}

func TestTargetedEventsPublishOnlyToSelectedActiveSeats(t *testing.T) {
	config := DefaultRoomConfig()
	config.ResumeTicks = 2
	world := &recordEventWorld{
		testWorld: &testWorld{players: make(map[ActorID]ActorState)},
		positions: map[ActorID]int32{1: 1, 2: 1, 3: 1, 4: 1},
	}
	room, err := newRoom("directed-events", RoomOptions{Config: config, NewWorld: func([]byte) (World, error) { return world, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })

	alice, a := joinTest(t, room, 88, "alice", nil)
	world.events = []WorldEvent{{Kind: 1, Recipients: &EventRecipients{Only: []ActorID{2}}}}
	bob, b := joinTest(t, room, 49, "bob", nil)
	expectDirectedEvents(t, alice, 2, 0, world.events)
	expectDirectedEvents(t, bob, 2, 0, world.events)
	world.events = nil
	carol, c := joinTest(t, room, 20, "carol", nil)
	first, second, third := ActorID(a.ActorId), ActorID(b.ActorId), ActorID(c.ActorId)
	const absent ActorID = 2000

	// All three observers share one AOI projection. The wire batches must
	// still differ by seat, and filtering must keep original event indices.
	world.events = []WorldEvent{
		{Kind: 1, Payload: []byte("broadcast")},
		{Kind: 2, Recipients: &EventRecipients{Only: []ActorID{second, second}}, Payload: []byte{0xfe, 0, 0x07}},
		{Kind: 3, Recipients: &EventRecipients{Except: []ActorID{second}}, Payload: []byte("everybody except bob")},
		{Kind: 4, Recipients: &EventRecipients{Only: []ActorID{}}, Payload: []byte("explicitly nobody")},
		{Kind: 5, Recipients: &EventRecipients{Only: []ActorID{second, first, absent}, Except: []ActorID{first}},
			Payload: []byte("selected and then subtracted")},
		{Kind: 6, Recipients: &EventRecipients{Only: []ActorID{targetID, absent}}, Payload: []byte("no matching seats")},
	}
	advanceTest(t, room, 1)
	expectDirectedEvents(t, alice, 4, 0, world.events, 0, 2)
	expectDirectedEvents(t, bob, 4, 0, world.events, 0, 1, 4)
	expectDirectedEvents(t, carol, 4, 0, world.events, 0, 2)
	for _, p := range []*peer{alice, bob, carol} {
		expectDirectedEvents(t, p, 4, 0, world.events)
	}

	// Selections intersect spatial visibility, including Source and Target.
	world.positions[third] = 21
	world.events = []WorldEvent{
		{Kind: 1, Area: &EventPosition{X: 1}, Recipients: &EventRecipients{Only: []ActorID{third}}},
		{Kind: 2, Target: third, Recipients: &EventRecipients{Only: []ActorID{first, second}}},
		{Kind: 3, Area: &EventPosition{X: 21}, Recipients: &EventRecipients{Only: []ActorID{third}}},
		{Kind: 4, Source: first, Recipients: &EventRecipients{Only: []ActorID{second}}},
	}
	advanceTest(t, room, 1)
	expectDirectedEvents(t, alice, 5, 0, world.events)
	expectDirectedEvents(t, bob, 5, 0, world.events, 3)
	expectDirectedEvents(t, carol, 5, 0, world.events, 2)

	// An expired seat never routes to a later connection, even when that
	// connection has the same principal.
	carol.gone.Store(true)
	world.events = []WorldEvent{{Kind: 7, Recipients: &EventRecipients{Only: []ActorID{third, absent}}}}
	advanceTest(t, room, 3)
	if room.seats[third] != nil {
		t.Fatal("test did not expire the original seat")
	}
	rejoined, fresh := joinTest(t, room, 58, "carol", nil)
	if fresh.ActorId == c.ActorId {
		t.Fatal("test did not create a new seat")
	}
	advanceTest(t, room, 1)
	for _, p := range []*peer{alice, bob, carol, rejoined} {
		expectDirectedEvents(t, p, 10, 0, world.events)
	}
}

func TestTargetedEventsRespectCustomActorVisibility(t *testing.T) {
	world := &recordEventWorld{
		testWorld: &testWorld{players: make(map[ActorID]ActorState)},
		positions: map[ActorID]int32{1: 1, 2: 1},
	}
	room, err := newRoom("directed-policy", RoomOptions{
		Config:   DefaultRoomConfig(),
		NewWorld: func([]byte) (World, error) { return world, nil },
		VisibleActor: func(_ ActorState, subject ActorState) bool {
			return subject.ID != 1
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	alice, _ := joinTest(t, room, 33, "alice", nil)
	bob, _ := joinTest(t, room, 34, "bob", nil)
	recipients := &EventRecipients{Only: []ActorID{1, 2}}
	world.events = []WorldEvent{
		{Kind: 1, Source: 1, Recipients: recipients},
		{Kind: 2, Target: 1, Recipients: recipients},
		{Kind: 3, Source: 2, Recipients: recipients},
	}
	advanceTest(t, room, 1)
	expectDirectedEvents(t, alice, 3, 0, world.events, 0, 1, 2)
	expectDirectedEvents(t, bob, 3, 0, world.events, 2)
}

func TestTargetedEventsFilterTheLastFrameIndex(t *testing.T) {
	room, world := newRecordEventRoom(t)
	alice, _ := joinTest(t, room, 65, "alice", nil)
	bob, b := joinTest(t, room, 66, "bob", nil)
	world.events = make([]WorldEvent, 64)
	indices := make([]int, len(world.events))
	for index := range world.events {
		world.events[index].Kind = 1
		indices[index] = index
	}
	world.events[63] = WorldEvent{
		Kind: 2, Recipients: &EventRecipients{Only: []ActorID{ActorID(b.ActorId)}}, Payload: []byte("last private event"),
	}

	advanceTest(t, room, 1)
	expectDirectedEvents(t, alice, 3, 0, world.events, indices[:63]...)
	expectDirectedEvents(t, bob, 3, 0, world.events, indices...)
}

func TestTargetedEventProjectionKeepsIndicesAcrossMaskWords(t *testing.T) {
	config := DefaultRoomConfig()
	config.MaxEventsPerTick = MaxRoomEventsPerTick
	world := &recordEventWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)},
		positions: map[ActorID]int32{1: 1, 2: 1, 3: 1}}
	room, err := newRoom("large-directed-events", RoomOptions{Config: config, NewWorld: func([]byte) (World, error) { return world, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	alice, a := joinTest(t, room, 65, "alice", nil)
	bob, b := joinTest(t, room, 66, "bob", nil)
	carol, c := joinTest(t, room, 67, "carol", nil)

	world.events = make([]WorldEvent, config.MaxEventsPerTick)
	for i := range world.events {
		world.events[i] = WorldEvent{Kind: 1, Unreliable: true, Recipients: &EventRecipients{Only: []ActorID{}}}
	}
	last := len(world.events) - 1
	world.events[63] = WorldEvent{Kind: 2}
	world.events[64] = WorldEvent{Kind: 3, Recipients: &EventRecipients{Only: []ActorID{ActorID(b.ActorId)}}}
	world.events[128] = WorldEvent{Kind: 4, Recipients: &EventRecipients{Only: []ActorID{ActorID(a.ActorId), ActorID(c.ActorId)}}}
	world.events[last] = WorldEvent{Kind: 5, Recipients: &EventRecipients{Except: []ActorID{ActorID(b.ActorId)}}}
	advanceTest(t, room, 1)
	expectDirectedEvents(t, alice, 4, 0, world.events, 63, 128, last)
	expectDirectedEvents(t, bob, 4, 0, world.events, 63, 64)
	expectDirectedEvents(t, carol, 4, 0, world.events, 63, 128, last)
}

func TestTargetedRecordEventsKeepTheirRecipientsAcrossPendingViews(t *testing.T) {
	room, world := newRecordEventRoom(t)
	alice, a := joinTest(t, room, 44, "alice", nil)
	bob, _ := joinTest(t, room, 46, "bob", nil)
	world.records = recordEventBulkView()
	for i := range world.records {
		world.records[i].Owner = ActorID(a.ActorId)
	}
	onlyAlice := &EventRecipients{Only: []ActorID{ActorID(a.ActorId)}}
	emitted := []WorldEvent{
		{Kind: 1, Recipients: onlyAlice, Area: &EventPosition{X: 1}, AfterRecords: true, Payload: []byte("leave before delivery")},
		{Kind: 2, Recipients: onlyAlice, AfterRecords: true, Payload: []byte("alice only")},
		{Kind: 3, Recipients: &EventRecipients{Except: []ActorID{ActorID(a.ActorId)}}, AfterRecords: true, Payload: []byte("bob only")},
		{Kind: 4, Payload: []byte("immediate")},
	}
	world.events = emitted
	advanceTest(t, room, 1)
	expectDirectedEvents(t, alice, 3, 0, emitted, 3)
	expectDirectedEvents(t, bob, 3, 0, emitted, 3)
	expectDirectedEvents(t, bob, 3, 2, emitted, 2)
	expectDirectedEvents(t, bob, 3, 0, emitted)

	world.events = nil
	world.positions[1] = 21
	advanceTest(t, room, 1)
	world.positions[1] = 1
	advanceTest(t, room, 1)
	for part := range recordBurst {
		patch := recvTest(t, alice).GetRecords()
		if patch == nil || patch.Tick != 3 || patch.PartIndex != uint32(part) || !patch.MoreParts {
			t.Fatalf("client must receive the initial record pages before directed effects: %v", patch)
		}
	}
	advanceTest(t, room, 1)
	readRecordBaseline(t, alice, 3, recordBurst)
	expectDirectedEvents(t, alice, 3, 3, emitted, 1)
	expectDirectedEvents(t, alice, 3, 0, emitted)
	expectDirectedEvents(t, bob, 3, 0, emitted)

	for i := range world.records {
		world.records[i].Data = bytes.Repeat([]byte{2}, 1024)
	}
	world.events = []WorldEvent{{Kind: 5, Recipients: onlyAlice, AfterRecords: true, Payload: []byte("pending on old connection")}}
	advanceTest(t, room, 1)
	if len(room.seats[ActorID(a.ActorId)].recordEvents.batches) != 1 {
		t.Fatal("test did not leave a directed effect pending at reconnect")
	}
	world.events = []WorldEvent{{Kind: 6, Recipients: onlyAlice, Payload: []byte("emitted at new welcome")}}
	resumed, welcome := joinTest(t, room, 47, "", a.ResumeToken)
	if welcome.ActorId != a.ActorId || !alice.gone.Load() || !welcome.RecordBaselinePending {
		t.Fatal("test did not replace the original connection with a deferred baseline")
	}
	world.events = nil
	for part := range recordBurst {
		patch := recvTest(t, resumed).GetRecords()
		if patch == nil || patch.Tick != welcome.Baseline.Tick || patch.PartIndex != uint32(part) || !patch.MoreParts {
			t.Fatalf("historical effect or invalid baseline page on reconnect: %v", patch)
		}
	}
	advanceTest(t, room, 1)
	readRecordBaseline(t, resumed, welcome.Baseline.Tick, recordBurst)
	expectDirectedEvents(t, resumed, 9, 0, world.events)
	expectDirectedEvents(t, bob, 9, 0, world.events)

	world.events = []WorldEvent{{Kind: 7, Recipients: onlyAlice, Payload: []byte("after reconnect")}}
	advanceTest(t, room, 1)
	expectDirectedEvents(t, resumed, 10, 0, world.events, 0)
	expectDirectedEvents(t, bob, 10, 0, world.events)
}

func readRecordBaseline(t *testing.T, p *peer, tick uint64, part int) {
	t.Helper()
	for {
		patch := recvTest(t, p).GetRecords()
		if patch == nil || patch.Tick != tick || patch.PartIndex != uint32(part) {
			t.Fatalf("expected remaining pages for tick %d before any effect: %v", tick, patch)
		}
		if !patch.MoreParts {
			return
		}
		part++
	}
}

func TestEventRecipientLimitsAndFrozenLists(t *testing.T) {
	only := []ActorID{3, 1, 3}
	except := []ActorID{9, 2, 9}
	config := DefaultRoomConfig()
	normalize := func(recipients *EventRecipients) (Frame, error) {
		return normalizeFrame(Frame{Events: []WorldEvent{{Kind: 1, Recipients: recipients}}}, TickInput{Tick: 1}, config)
	}
	raw := &EventRecipients{Only: only, Except: except}
	frame, err := normalize(raw)
	if err != nil {
		t.Fatal(err)
	}
	got := frame.Events[0].Recipients
	if got == nil || !slices.Equal(got.Only, []ActorID{1, 3}) || !slices.Equal(got.Except, []ActorID{2, 9}) ||
		!slices.Equal(only, []ActorID{3, 1, 3}) || !slices.Equal(except, []ActorID{9, 2, 9}) {
		t.Fatalf("event recipients were not canonicalized privately: %+v, raw %v and %v", got, only, except)
	}
	digest := frameDigest(frame)
	only[0], except[0] = 8, 8
	raw.Only, raw.Except = nil, nil
	if frameDigest(frame) != digest {
		t.Fatal("normalized event retained mutable world recipients")
	}

	duplicated := make([]ActorID, 65)
	for i := range duplicated {
		duplicated[i] = 1
	}
	if _, err := normalize(&EventRecipients{Only: duplicated[:64], Except: duplicated[:64]}); err != nil {
		t.Fatalf("the maximum supported room audience was rejected: %v", err)
	}
	for _, tc := range []struct {
		name       string
		recipients EventRecipients
	}{
		{"oversized only", EventRecipients{Only: duplicated}},
		{"oversized except", EventRecipients{Except: duplicated}},
		{"zero in only", EventRecipients{Only: []ActorID{1, 0}}},
		{"zero in except", EventRecipients{Except: []ActorID{1, 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalize(&tc.recipients); err == nil {
				t.Fatal("invalid recipient selection was accepted")
			}
		})
	}
}

func TestReplayCanonicalizesEventRecipientsButDetectsAudienceChanges(t *testing.T) {
	recipients := EventRecipients{Only: []ActorID{7, 3, 7}, Except: []ActorID{9, 6, 9}}
	onlyNobody := EventRecipients{Only: []ActorID{}}
	factory := func([]byte) (World, error) {
		return &eventTestWorld{
			testWorld: &testWorld{players: make(map[ActorID]ActorState)},
			events: map[Tick][]WorldEvent{
				1: {{Kind: 1, Recipients: &recipients}},
				2: {{Kind: 1, Recipients: &onlyNobody}},
			},
		}, nil
	}
	var journal bytes.Buffer
	room, err := newRoom("recipients-replay", RoomOptions{Config: DefaultRoomConfig(), NewWorld: factory, Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	advanceTest(t, room, 2)
	room.finish(nil)
	rules := ReplayRulesets{"test/v1": factory}

	recipients.Only = []ActorID{3, 7}
	recipients.Except = []ActorID{6, 9}
	if report, err := rules.Verify(bytes.NewReader(journal.Bytes()), nil, false); err != nil || !report.Complete || report.LastTick != 2 {
		t.Fatalf("equivalent recipient lists did not verify the replay: %+v, %v", report, err)
	}
	var divergence *ReplayDivergence
	recipients.Except = []ActorID{3, 6, 9}
	if _, err := rules.Verify(bytes.NewReader(journal.Bytes()), nil, false); !errors.As(err, &divergence) || divergence.Tick != 1 {
		t.Fatalf("exclusion changes did not change the replay at tick 1: %v", err)
	}
	recipients.Except = []ActorID{6, 9}
	onlyNobody.Only = nil
	if _, err := rules.Verify(bytes.NewReader(journal.Bytes()), nil, false); !errors.As(err, &divergence) || divergence.Tick != 2 {
		t.Fatalf("no recipients and broadcast were indistinguishable in the replay: %v", err)
	}
}
