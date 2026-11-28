//go:build windows && amd64

package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/wire"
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
	analytics, err := OpenSeatAnalytics(store, filepath.Join(t.TempDir(), "analytics.db"), "native-seat-fixture", nil)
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
	room, err := network.AddRoom(rand.Text(), netcode.RoomOptions{
		Config: roomConfig, NewWorld: func([]byte) (netcode.World, error) { return analyticsGNSWorld{}, nil },
		ObserveSeats: analytics.Observer("fixture"), Active: online.Load,
	})
	if err != nil {
		t.Fatal(err)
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
			if err != nil || len(page.Events) > expected {
				t.Fatalf("seat analytics returned unexpected records: %+v, err %v, want %d", page, err, expected)
			}
			if len(page.Events) != expected {
				return false
			}
			for _, event := range page.Events {
				item := row{kind: event.Kind}
				if err := json.Unmarshal(event.Properties, &item); err != nil || event.Account != "" || item.Epoch != strconv.FormatUint(room.Epoch(), 10) {
					t.Fatalf("invalid GNS analytics metadata: %+v %v", event, err)
				}
				events = append(events, item)
			}
			slices.Reverse(events)
			return true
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
}
