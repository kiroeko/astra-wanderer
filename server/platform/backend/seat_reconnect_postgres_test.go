package backend

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresManagedReconnectReleaseFencesOlderAuthority(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	for _, refresh := range []bool{false, true} {
		name := "stale_checkpoint"
		if refresh {
			name = "newer_checkpoint_preserves_other_seat"
		}
		t.Run(name, func(t *testing.T) {
			f := prepareRecoveryDirectory(t, ctx, nil, netcode.ReconnectRetention{Duration: time.Minute, Managed: true})
			character := f.characters[0].ID
			f.wires[f.old].input <- netcode.TransportEvent{Connection: 1, Kind: netcode.Disconnected}
			var hold netcode.ReconnectHold
			analyticsEventually(t, ctx, func() bool {
				var err error
				hold, err = f.old.ReconnectHold(ctx, f.room.ID, character)
				if err != nil {
					t.Fatal(err)
				}
				return hold.Managed
			})
			if hold.Link.Actor == 0 || hold.Link.Version != 1 || time.Until(hold.Deadline) < 30*time.Second {
				t.Fatalf("mode policy did not reach the actual reservation: %+v", hold)
			}
			if err := f.left.directory.seats().ReleaseAtCheckpointBoundary(ctx, f.left.directory.seatAuthority(),
				f.room.ID, character, 100); !errors.Is(err, roomdirectory.ErrUnavailable) {
				t.Fatalf("a different host released the retained seat: %v", err)
			}
			if released, err := f.left.ReleaseReconnectHold(ctx, f.room.ID, character, hold); err != nil || released {
				t.Fatalf("a different runtime accepted the old release handle: %t %v", released, err)
			}
			if refresh {
				if released, err := f.old.ReleaseReconnectHold(ctx, f.room.ID, character, hold); err != nil || !released {
					t.Fatalf("expected confirmed managed release: %t %v", released, err)
				}
			} else {
				// A failed durable write must leave the original row and its cutoff
				// retryable after the room has erased the old bearer in memory.
				if _, err := f.store.db.ExecContext(ctx, `CREATE FUNCTION fail_test_release_fence() RETURNS trigger LANGUAGE plpgsql AS $$
					BEGIN RAISE EXCEPTION 'injected reconnect release write failure'; END $$;
					CREATE TRIGGER fail_test_release_fence BEFORE UPDATE OF checkpoint_min_tick ON hosted_rooms
					FOR EACH ROW EXECUTE FUNCTION fail_test_release_fence()`); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					if _, err := f.store.db.ExecContext(cleanup, `DROP FUNCTION IF EXISTS fail_test_release_fence() CASCADE`); err != nil {
						t.Error(err)
					}
				})
				if released, err := f.old.ReleaseReconnectHold(ctx, f.room.ID, character, hold); released || SQLState(err) != "P0001" {
					t.Fatalf("failed release was acknowledged: %t %v", released, err)
				}
				if exists, err := f.left.directory.seats().Contains(ctx, f.room.ID, character); err != nil || !exists {
					t.Fatalf("faulted release left partial durable changes: %t %v", exists, err)
				}
				if _, err := f.store.db.ExecContext(ctx, `DROP TRIGGER fail_test_release_fence ON hosted_rooms`); err != nil {
					t.Fatal(err)
				}
				if err := f.old.Reap(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if exists, err := f.left.directory.seats().Contains(ctx, f.room.ID, character); err != nil || exists {
				t.Fatalf("released room seat still visible across stores: %t %v", exists, err)
			}
			if err := f.old.directory.saveCheckpoint(ctx, f.checkpoint); !errors.Is(err, ErrConflict) {
				t.Fatalf("older image was still writable after durable release: %v", err)
			}
			if refresh {
				room, _ := f.old.localRoom(f.room.ID)
				data, err := room.Checkpoint(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.old.directory.saveCheckpoint(ctx, data); err != nil {
					t.Fatal(err)
				}
			}
			if !refresh {
				// Readmitting the same character makes the old principal list match
				// again. The release tick must still fence that queued image.
				grants, err := f.old.Reserve(ctx, f.room.ID, []Character{f.characters[0]})
				if err != nil {
					t.Fatal(err)
				}
				f.wires[f.old].join(t, ctx, 10, grants[0])
				if err := f.old.directory.saveCheckpoint(ctx, f.checkpoint); !errors.Is(err, roomdirectory.ErrUnavailable) {
					t.Fatalf("same principal readmission revalidated an older image: %v", err)
				}
				expireRecoveryHost(t, ctx, f, f.old)
				if _, err := f.left.directory.loadRecoveryCandidate(ctx, f.room.ID); !errors.Is(err, ErrNotFound) {
					t.Fatalf("older checkpoint could revive the released seat: %v", err)
				}
				assertDirectoryAuthority(t, ctx, f, nil)
				return
			}
			expireRecoveryHost(t, ctx, f, f.old)
			if err := f.left.restoreExpiredRooms(ctx); err != nil {
				t.Fatal(err)
			}
			local, found := f.left.localRoom(f.room.ID)
			if !found || local.Occupancy().Reconnecting != 1 ||
				len(local.Members()) != 1 || local.Members()[0].Principal != f.characters[1].ID {
				t.Fatal("newer checkpoint did not preserve the other seat exactly")
			}
			assertDirectoryAuthority(t, ctx, f, f.left)
		})
	}
}
