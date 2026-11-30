package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"github.com/kiroeko/astra-wanderer/server/platform/application/accountretirement"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/accesschanges"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/results"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresStandaloneRoomAuthority(t *testing.T) {
	fixture := testPostgresSelectedStore(t, "ASTRA_ROOMS_TEST_POSTGRES_DSN", identity.SchemaV1(), deletion.SchemaV1(), schema.PrimitivesV1(),
		characters.SchemaV1(), topics.SchemaV1(), worlds.SchemaV1(), results.SchemaV1(), directory.SchemaV1(),
		accesschanges.SchemaV1(), admission.SchemaV1())
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	host := newDirectoryTestHost(t, rand.Text())
	if err := host.ConfigurePersistence(fixture); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- host.network.Run(ctx) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if err := publishTestCluster(ctx, host, fixture, rand.Text()+rand.Text(), HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := host.ReleaseHost(cleanup); err != nil {
			t.Error(err)
		}
	})
	player, character := roomTestPlayer(t, ctx, fixture)
	room, err := host.Create(ctx, player.ID, directory.CreateRoom{Name: "Standalone world", Mode: "arena"}, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	character.roomAccess = roomAccessFor(player.Identity)
	grants, err := host.Reserve(ctx, room.ID, []Character{character})
	if err != nil || len(grants) != 1 || grants[0].Ticket == "" {
		t.Fatalf("reserve durable seat: %+v, %v", grants, err)
	}
	seat, err := directory.New(fixture.DB()).LocateSeat(ctx, room.ID, character.ID, player.ID, player.SessionID, 5)
	if err != nil || seat.State != "ready" || seat.Node == nil || seat.Node.ID != host.node.ID {
		t.Fatalf("locate reserved seat: %+v, %v", seat, err)
	}
	service := deletion.New(fixture.DB(), fixture.passwords, deletion.Effects{
		Quiesce: host.retireLocalAccount,
		Purge: func(ctx context.Context, tx *sql.Tx, account string) error {
			if err := accountretirement.RequireReleasedRoomsTx(ctx, tx, account); err != nil {
				return err
			}
			if err := worlds.DeleteOwnedTx(ctx, tx, account); err != nil {
				return err
			}
			return retireTestCharacters(ctx, tx, account, nil)
		},
	})
	retireTestAccount(t, ctx, fixture, service, player.ID)
	var rooms int
	if err := fixture.DB().QueryRowContext(ctx, "SELECT count(*) FROM hosted_rooms WHERE id = $1", room.ID).
		Scan(&rooms); err != nil || rooms != 0 {
		t.Fatalf("account retirement retained room: %d, %v", rooms, err)
	}
}
