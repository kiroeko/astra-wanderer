package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresMainQuestSerializesWithGuestSeatOnLinkedMap(t *testing.T) {
	store := testStore(t)
	for _, first := range []string{"main_quest", "guest_reservation"} {
		t.Run(first, func(t *testing.T) {
			s, owner, save := progressionFixture(t, store)
			_, guest, _ := progressionFixture(t, store)
			finishFixtureTutorial(t, store, owner.AccountID)
			finishFixtureTutorial(t, store, guest.AccountID)
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			db := store.DB()
			login := fixtureGameSession(t, store, guest.AccountID)
			root := directory.RoomView{ID: rand.Text(), Owner: owner.AccountID, WorldID: save.WorldID,
				CreateRoom: directory.CreateRoom{Mode: save.WorldMode, Personal: true, Unlisted: true}, Capacity: 4}
			child := root
			child.ID, child.Mode, child.ParentRoom = rand.Text(), "forest-chamber", root.ID
			host := directory.HostRegistration{
				Node: directory.Node{ID: rand.Text(), Role: directory.NodeCombined, API: "http://127.0.0.1:8080",
					UDP: "127.0.0.1:7777", DirectIP: true},
				Incarnation: rand.Text(), Lease: 30 * time.Second, Modes: []string{root.Mode, child.Mode},
				MaxRooms: 4, MaxConnections: 8, Fingerprints: map[string]string{},
			}
			authority := admission.HostAuthority{HostID: host.Node.ID, Incarnation: host.Incarnation}
			if _, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
				for _, account := range []string{owner.AccountID, guest.AccountID} {
					if err := s.awardPlayerExperience(ctx, tx, account, "world-entry", s.progression.ExperienceThresholds[4]); err != nil {
						return struct{}{}, err
					}
				}
				if _, err := admission.SetVisitPolicyTx(ctx, tx, save.WorldID, owner.AccountID, worlds.AnyoneMayRequest); err != nil {
					return struct{}{}, err
				}
				if err := admission.RequestTimedVisitTx(ctx, tx, save.WorldID, guest.AccountID, login.SessionID, gameplayReplyWindow); err != nil {
					return struct{}{}, err
				}
				if err := admission.ResolveVisitTx(ctx, tx, save.WorldID, owner.AccountID, guest.AccountID, "", true); err != nil {
					return struct{}{}, err
				}
				if err := directory.RegisterHostTx(ctx, tx, host); err != nil {
					return struct{}{}, err
				}
				for _, room := range []directory.RoomView{root, child} {
					if err := directory.PublishRoomTx(ctx, tx, host.Node.ID, host.Incarnation, room, "", "", false, false, 4); err != nil {
						return struct{}{}, err
					}
				}
				return struct{}{}, nil
			}); err != nil {
				t.Fatal(err)
			}
			granted, err := directory.New(db).BeginPersonalVisit(ctx, save.WorldID, guest.ID, login.SessionID, rand.Text(), "", admission.RequireEligibleVisitor)
			if err != nil {
				t.Fatal(err)
			}
			seats := admission.NewSeats(db)
			reservation := admission.PersonalSeatReservation{World: save.WorldID, Token: granted.Token,
				Room: child.ID, Character: guest.ID, Session: login.SessionID, Authority: authority}
			quest, _ := s.quests.Find("npc-test")
			where := RoomObservation{ID: root.ID, Mode: root.Mode, Owner: owner.AccountID, WorldID: save.WorldID, Personal: true}

			startMain := func(beforeWorld, afterLock func(*sql.Tx) error) error {
				_, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
					if beforeWorld != nil {
						if err := beforeWorld(tx); err != nil {
							return struct{}{}, err
						}
					}
					if _, err := worlds.LockPersonalTx(ctx, tx, save.WorldID); err != nil {
						return struct{}{}, err
					}
					if afterLock != nil {
						if err := afterLock(tx); err != nil {
							return struct{}{}, err
						}
					}
					return struct{}{}, s.startMainQuest(ctx, tx, owner.AccountID, quest, where)
				})
				return err
			}
			reserve := func(beforeWorld, afterLock func(*sql.Tx) error) error {
				return seats.ClaimPrepared(ctx, authority, child.ID, []admission.Member{{Account: guest.AccountID,
					Character: guest.ID, RoomAccess: &admission.AccessRef{Session: login.SessionID}}}, func(ctx context.Context, tx *sql.Tx) error {
					if beforeWorld != nil {
						if err := beforeWorld(tx); err != nil {
							return err
						}
					}
					if err := admission.RecordPersonalReservationTx(ctx, tx, reservation); err != nil {
						return err
					}
					if afterLock != nil {
						return afterLock(tx)
					}
					return nil
				})
			}
			committing, waiting := startMain, reserve
			denied := admission.ErrForbidden
			if first == "guest_reservation" {
				committing, waiting, denied = reserve, startMain, errMainQuestGuests
			}
			locked, release := make(chan struct{}), make(chan struct{})
			firstDone := make(chan error, 1)
			go func() {
				firstDone <- committing(nil, func(*sql.Tx) error {
					close(locked)
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
			}()
			select {
			case err := <-firstDone:
				t.Fatalf("first transaction could not hold the world: %v", err)
			case <-locked:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			waitPID, secondDone := make(chan int, 1), make(chan error, 1)
			go func() {
				secondDone <- waiting(func(tx *sql.Tx) error {
					var pid int
					err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid)
					waitPID <- pid
					return err
				}, nil)
			}()
			var pid int
			select {
			case pid = <-waitPID:
			case err := <-secondDone:
				t.Fatalf("second transaction did not reach the world lock: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			for {
				var blocked bool
				if err := db.QueryRowContext(ctx, `SELECT cardinality(pg_blocking_pids($1))>0`, pid).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case err := <-secondDone:
					t.Fatalf("second transaction bypassed the world lock: %v", err)
				case <-time.After(10 * time.Millisecond):
				}
			}
			close(release)
			if err := <-firstDone; err != nil {
				t.Fatal(err)
			}
			if err := <-secondDone; !errors.Is(err, denied) {
				t.Fatalf("later operation returned %v, want %v", err, denied)
			}
			if first == "guest_reservation" {
				if err := seats.Release(ctx, authority.Incarnation, child.ID, guest.ID); err != nil {
					t.Fatal(err)
				}
				if err := startMain(nil, nil); err != nil {
					t.Fatalf("released child-map seat continued to block the quest: %v", err)
				}
			}
			if held, err := seats.Contains(ctx, child.ID, guest.ID); err != nil || held {
				t.Fatalf("world admitted a guest during the main quest: %v (%v)", held, err)
			}
		})
	}
}
