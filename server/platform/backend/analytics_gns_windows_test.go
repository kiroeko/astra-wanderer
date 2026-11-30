//go:build windows && amd64

package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"google.golang.org/protobuf/proto"
)

type analyticsGNSWorld struct{}

func (analyticsGNSWorld) Close() error                         { return nil }
func (analyticsGNSWorld) TickRate() uint32                     { return 60 }
func (analyticsGNSWorld) InitialFrame() (netcode.Frame, error) { return netcode.Frame{}, nil }
func (analyticsGNSWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands))}
	for _, member := range input.Players {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: member.Actor})
	}
	return frame, nil
}

func TestPostgresSeatAnalyticsGNS(t *testing.T) {
	store, reader := testPostgresStore(t), testPostgresStore(t)
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		t.Skip("set ASTRA_NATIVE_DLL to exercise the native UDP bridge")
	}
	lib, err := gns.Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := lib.Listen("127.0.0.1:0", 8, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(endpoint, config)
	if err != nil {
		endpoint.Close()
		t.Fatal(err)
	}
	defer network.Close()
	analytics, err := OpenRoomAnalytics(store, filepath.Join(t.TempDir(), "analytics.db"), "native-seat-fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = network.Close()
		closeCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := analytics.Close(closeCtx); err != nil {
			t.Error(err)
		}
	}()
	var online atomic.Bool
	online.Store(true)
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.ResumeTicks = 90
	lifecycle := make(chan PlatformEvent, 8)
	dispatchCtx, stopDispatch := context.WithCancel(context.Background())
	events, err := NewPlatformEvents(dispatchCtx, PlatformEventOptions{Handlers: []PlatformEventHandler{
		func(_ context.Context, event PlatformEvent) error { lifecycle <- event; return nil },
	}})
	if err != nil {
		stopDispatch()
		t.Fatal(err)
	}
	defer func() {
		stopDispatch()
		events.Wait()
	}()
	rooms, err := NewRooms(network, roomdirectory.Node{ID: "native-seat-fixture", API: "http://127.0.0.1:8080",
		UDP: fmt.Sprintf("127.0.0.1:%d", endpoint.Port())}, []Mode{{Key: "fixture", Options: netcode.RoomOptions{
		Config: roomConfig, NewWorld: func([]byte) (netcode.World, error) { return analyticsGNSWorld{}, nil },
		ObserveSeats: analytics.SeatObserver("fixture"), Active: online.Load,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewAPI(store, rooms, APIOptions{Events: events,
		Templates: []CharacterTemplate{{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)}}}); err != nil {
		t.Fatal(err)
	}
	owner := roomTestSession(t, ctx, store, Player, "game")
	view, err := rooms.Create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Lifecycle fixture", Mode: "fixture"}, "")
	if err != nil {
		t.Fatal(err)
	}
	room, exists := network.Room(view.ID)
	if !exists {
		t.Fatal("local authority did not create a room")
	}
	go func() { _ = network.Run(ctx) }()
	reserve := func(principal string) []byte {
		t.Helper()
		grants, err := room.ReserveSeats(ctx, []netcode.Admission{{Principal: principal}}, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return grants[0].Ticket[:]
	}
	join := func(ticket, resume []byte) (*gns.Endpoint, netcode.Connection, *wire.Welcome) {
		t.Helper()
		client, conn, err := lib.Dial(fmt.Sprintf("127.0.0.1:%d", endpoint.Port()), true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		packet, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Join{
			Join: &wire.Join{Version: netcode.ProtocolVersion, Room: room.Name(), Ticket: ticket, ResumeToken: resume},
		}})
		if err != nil {
			t.Fatal(err)
		}
		var welcome *wire.Welcome
		analyticsEventually(t, ctx, func() bool {
			if err := client.Pump(); err != nil {
				t.Fatal(err)
			}
			for {
				event, available, err := client.Read()
				if err != nil {
					t.Fatal(err)
				}
				if !available {
					return false
				}
				switch event.Kind {
				case netcode.Connected:
					if accepted, err := client.Send(conn, packet, netcode.Reliable); !accepted || err != nil {
						t.Fatalf("send GNS join: %v %v", accepted, err)
					}
				case netcode.Disconnected:
					t.Fatalf("GNS connection closed before the Welcome: %d", event.Reason)
				case netcode.Message:
					var response wire.Packet
					if err := proto.Unmarshal(event.Data, &response); err != nil || response.GetFailure() != nil {
						t.Fatalf("GNS join response %s: %v", response.String(), err)
					}
					if welcome = response.GetWelcome(); welcome != nil {
						return true
					}
				}
			}
		})
		return client, conn, welcome
	}
	type row struct {
		kind     string
		Actor    uint32
		Epoch    string
		Sequence string `json:"seat_sequence"`
		Link     string
		Reason   netcode.SeatLeaveReason
	}
	read := func(expected int) []row {
		t.Helper()
		var events []row
		analyticsEventually(t, ctx, func() bool {
			page, err := reader.ReadAnalytics(ctx, AnalyticsQuery{Room: room.Name()})
			if err != nil {
				t.Fatalf("seat analytics returned unexpected records: %+v, err %v, want %d", page, err, expected)
			}
			events = events[:0]
			for _, event := range page.Events {
				if event.Kind == roomCreatedAnalytics {
					continue
				}
				item := row{kind: event.Kind}
				if err := json.Unmarshal(event.Properties, &item); err != nil || event.Account != "" || item.Epoch != strconv.FormatUint(room.Epoch(), 10) {
					t.Fatalf("invalid GNS analytics metadata: %+v %v", event, err)
				}
				events = append(events, item)
			}
			slices.Reverse(events)
			if len(events) > expected {
				t.Fatalf("more seat events than expected: %+v", events)
			}
			return len(events) == expected
		})
		return events
	}
	ticket := reserve("primary-character")
	read(0) // A durable seat reservation does not by itself join UDP.
	first, firstLink, original := join(ticket, nil)
	firstRows := read(1)
	if firstRows[0].kind != seatJoinedAnalytics || firstRows[0].Sequence != "1" || firstRows[0].Actor != original.ActorId {
		t.Fatalf("first actual UDP attach: %+v", firstRows)
	}
	first.Disconnect(firstLink, false)
	analyticsEventually(t, ctx, func() bool {
		return slices.ContainsFunc(room.Members(), func(member netcode.RoomMember) bool {
			return member.Principal == "primary-character" && member.State == netcode.MemberReconnecting
		})
	})
	read(1) // Losing a link does not end the seat during its resume window.
	_, _, resumed := join(nil, original.ResumeToken)
	if resumed.ActorId != original.ActorId || resumed.Baseline.Epoch != original.Baseline.Epoch {
		t.Fatal("resume changed the actor or room authority")
	}
	resumeRows := read(2)
	if resumeRows[1].kind != seatResumedAnalytics || resumeRows[1].Sequence != "2" || resumeRows[1].Link != "2" || resumeRows[1].Actor != original.ActorId {
		t.Fatalf("same-seat resume: %+v", resumeRows)
	}
	if err := room.Leave(ctx, "primary-character"); err != nil {
		t.Fatal(err)
	}
	left := read(3)[2]
	if left.kind != seatLeftAnalytics || left.Sequence != "3" || left.Reason != netcode.SeatExplicitLeave || left.Actor != original.ActorId {
		t.Fatalf("explicit terminal leave: %+v", left)
	}
	ttlPeer, ttlLink, ttl := join(reserve("timeout-character"), nil)
	read(4)
	ttlPeer.Disconnect(ttlLink, false)
	expired := read(5)[4]
	if expired.Actor != ttl.ActorId || expired.Reason != netcode.SeatResumeExpired || expired.Sequence != "2" {
		t.Fatalf("resume window expiry: %+v", expired)
	}
	_, _, fenced := join(reserve("authority-character"), nil)
	read(6)
	online.Store(false)
	authority := read(7)[6]
	if authority.Actor != fenced.ActorId || authority.Reason != netcode.SeatAuthorityLost || authority.Sequence != "2" {
		t.Fatalf("authority-loss terminal leave: %+v", authority)
	}
	analyticsEventually(t, ctx, func() bool { return analytics.Stats().Journaled == 7 })
	if stats := analytics.Stats(); stats.Dropped != 0 || stats.JournalRejected != 0 || stats.Journaled != 7 {
		t.Fatalf("unexpected observation losses: %+v", stats)
	}
	var primaryID string
	for i, want := range []struct {
		stage     RealtimeStage
		sequence  uint64
		principal string
		reason    netcode.SeatLeaveReason
	}{
		{RealtimeStarted, 1, "primary-character", ""},
		{RealtimeResumed, 2, "primary-character", ""},
		{RealtimeEnded, 3, "primary-character", netcode.SeatExplicitLeave},
		{RealtimeStarted, 1, "timeout-character", ""},
		{RealtimeEnded, 2, "timeout-character", netcode.SeatResumeExpired},
		{RealtimeStarted, 1, "authority-character", ""},
		{RealtimeEnded, 2, "authority-character", netcode.SeatAuthorityLost},
	} {
		event := waitRealtimeLifecycle(t, ctx, lifecycle)
		rt := event.Realtime
		if rt.Transport != RealtimeRoomGNS || rt.Node != "native-seat-fixture" || rt.Mode != "fixture" ||
			rt.Room != view.ID || rt.Epoch != room.Epoch() || rt.Stage != want.stage || rt.Sequence != want.sequence ||
			rt.Principal != want.principal || rt.EndReason != RealtimeEndReason(want.reason) {
			t.Fatalf("GNS lifecycle event %d: %+v", i, rt)
		}
		if i == 0 {
			primaryID = rt.ID
		}
		if i < 3 && (rt.ID != primaryID || rt.Resumed != (i == 1)) {
			t.Fatalf("recovery changed the logical session: %+v", rt)
		}
	}
	select {
	case extra := <-lifecycle:
		t.Fatalf("unexpected lifecycle event: %+v", extra.Realtime)
	default:
	}
}
