package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	tournamentapp "github.com/kiroeko/astra-wanderer/server/platform/application/tournaments"
	tournamenthttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresStandaloneTournamentsWithoutRoomHost(t *testing.T) {
	fixture := testPostgresSelectedStore(t, "ASTRA_TOURNAMENTS_TEST_POSTGRES_DSN", identity.SchemaV1(), deletion.SchemaV1(), staff.SchemaV1(),
		schema.PrimitivesV1(), characters.SchemaV1(), tournaments.SchemaV1())
	ctx, db := t.Context(), fixture.DB()
	player, character := roomTestPlayer(t, ctx, fixture)
	operator := roomTestSession(t, ctx, fixture, Operator, "operator")
	players, err := tournamentapp.NewPlayers(db, fixture.ownsCharacter)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := tournamentapp.NewAdministration(db)
	if err != nil {
		t.Fatal(err)
	}
	mode := "sprint-" + rand.Text()
	mux := http.NewServeMux()
	gameRoutes, adminRoutes := standalonePolicies(t, db, mux)
	if err := tournamenthttp.RegisterPlayers(gameRoutes, players, tournamenthttp.Operations{}); err != nil {
		t.Fatal(err)
	}
	if err := tournamenthttp.RegisterOperator(adminRoutes, admin, func(key string, scoring tournaments.ScoringKind) bool {
		return key == mode && scoring == tournaments.Scores
	}); err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(mux)
	defer host.Close()
	input, err := json.Marshal(tournaments.Schedule{Mode: mode, Name: "Independent sprint",
		StartsAt: time.Now().Add(-time.Minute), EndsAt: time.Now().Add(time.Hour), RewardGold: 1,
		ScoringPolicy: tournaments.ScoringPolicy{Scoring: tournaments.Scores}})
	if err != nil {
		t.Fatal(err)
	}
	const operations = "/v1/admin/tournaments"
	roomTestRequest(t, ctx, host, "POST", operations, player.AccessToken, string(input), 403, nil)
	var instance tournaments.Instance
	roomTestRequest(t, ctx, host, "POST", operations, operator.AccessToken, string(input), 200, &instance)
	path := "/v1/tournaments/" + instance.ID
	roomTestRequest(t, ctx, host, "POST", path+"/entries", player.AccessToken, `{"character_id":"`+character.ID+`"}`, 204, nil)
	roomTestRequest(t, ctx, host, "GET", path+"/entries?character_id="+character.ID, player.AccessToken, "", 200, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/rooms", player.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/characters/"+character.ID+"/inventory", player.AccessToken, "", 404, nil)
	key := rand.Text()
	for range 2 {
		roomTestRequest(t, ctx, host, "POST", operations+"/"+instance.ID+"/cancel", operator.AccessToken,
			`{"reason":"Scheduled maintenance"}`, 200, nil, key)
	}
	var audits int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM audit_log WHERE actor_id=$1 AND action=$2 AND target=$3",
		operator.ID, tournamentapp.CancelAction, instance.ID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("cancellation audit count: %d, %v", audits, err)
	}
	accountDeletion := deletion.New(db, fixture.passwords, deletion.Effects{
		LockDependencies: tournaments.LockForAccountRetirementTx,
		Purge: func(ctx context.Context, tx *sql.Tx, account string) error {
			return retireTestCharacters(ctx, tx, account, tournaments.RetireCharactersTx)
		},
	})
	retireTestAccount(t, ctx, fixture, accountDeletion, player.ID)
	var remaining int
	if err := db.QueryRowContext(ctx, "SELECT entrant_count FROM tournaments WHERE id = $1", instance.ID).
		Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("departing entry left the wrong entrant count: %d, %v", remaining, err)
	}
}
