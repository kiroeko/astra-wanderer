package assembly

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	configapp "github.com/kiroeko/astra-wanderer/server/platform/application/configs"
	confighttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/configs"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
)

func TestPostgresConfigurationFromEmptyDatabase(t *testing.T) {
	ctx, db := emptyDB(t, "ASTRA_CONFIGS_TEST_POSTGRES_DSN")
	installTwice(t, ctx, db, identity.SchemaV1(), staff.SchemaV1(), topics.SchemaV1(), configs.SchemaV1())
	checkTables(t, ctx, db, "accounts", "auth_sessions", "operator_acl_templates", "operator_factors", "operator_password_resets",
		"audit_log", "operator_mutation_receipts", "platform_schema_components", "live_topics", "account_segments", "config_contracts", "config_releases")
	configurations := configs.New(db, func(ctx context.Context, tx *sql.Tx, key string) error {
		return topics.Advance(ctx, tx, "config:"+key)
	})
	publisher, err := configapp.NewPublication(db, configurations)
	if err != nil {
		t.Fatal(err)
	}
	passwords := credentials.NewPasswords()
	app := newRoutes(t, db, passwords)
	if err := confighttp.RegisterPlayer(app.player, configurations); err != nil {
		t.Fatal(err)
	}
	if err := confighttp.RegisterOperator(app.operator, configurations, publisher); err != nil {
		t.Fatal(err)
	}
	client := newClient(t, ctx, app.mux)
	player := client.login(t, "explorer")
	admin := operatorSession(t, ctx, db, passwords)
	const releasePath = "/v1/admin/configs"
	client.request(t, http.MethodGet, releasePath, player.AccessToken, "", http.StatusForbidden, nil)
	var published, retry, resolved configs.Release
	const initial = `{"key":"weather","rollout_percent":100,"value":{"rain":0}}`
	client.request(t, http.MethodPost, releasePath, admin.AccessToken, initial, http.StatusOK, &published, "initial-weather")
	client.request(t, http.MethodPost, releasePath, admin.AccessToken, initial, http.StatusOK, &retry, "initial-weather")
	if published.ID == "" || retry.ID != published.ID {
		t.Fatalf("retry changed release: %+v, %+v", published, retry)
	}
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	input := `{"key":"weather","rollout_percent":100,"effective_at":"` + future + `","value":{"rain":1}}`
	var scheduled configs.Release
	client.request(t, http.MethodPost, releasePath, admin.AccessToken, input, http.StatusOK, &scheduled, "future-weather")
	checkCount(t, ctx, db, 2, "SELECT revision FROM live_topics WHERE topic = 'config:weather'")
	client.request(t, http.MethodGet, "/v1/configs/weather", player.AccessToken, "", http.StatusOK, &resolved)
	if resolved.ID != published.ID {
		t.Fatal("scheduled release became visible before its effective time")
	}
	if _, err := db.ExecContext(ctx, `UPDATE config_releases SET effective_at = statement_timestamp() WHERE id = $1::bigint`, scheduled.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := configurations.ActivateDue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	checkCount(t, ctx, db, 3, "SELECT revision FROM live_topics WHERE topic = 'config:weather'")
	checkCount(t, ctx, db, 2, "SELECT count(*) FROM audit_log WHERE action = 'publish_config' AND target = 'weather'")
	client.request(t, http.MethodGet, "/v1/configs/weather", player.AccessToken, "", http.StatusOK, &resolved)
	if resolved.ID != scheduled.ID {
		t.Fatal("activated release was not visible to the player")
	}
}
