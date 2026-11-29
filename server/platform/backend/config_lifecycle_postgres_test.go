package backend

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

func TestPostgresConfigResetCancelsEarlierSchedule(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	user := postgresConfigOperator(t, store)
	key := rand.Text()
	spec := configs.Definition{Key: key, Schema: json.RawMessage(`{"type":"object"}`), DefaultValue: json.RawMessage(`{}`)}
	if err := store.Configs.Register(ctx, spec); err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err := store.db.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	future := now.Add(time.Hour)
	scheduled, err := store.configPublication.Publish(ctx, user, "old-schedule", configs.Publication{
		Key: key, RolloutPercent: 100, EffectiveAt: &future, Value: json.RawMessage(`{"old":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	reset, err := store.configPublication.Reset(ctx, user, "reset", key)
	if err != nil || !reset.Reset {
		t.Fatalf("reset: %+v %v", reset, err)
	}
	immediate, err := store.configPublication.Publish(ctx, user, "post-reset", configs.Publication{
		Key: key, RolloutPercent: 100, Value: json.RawMessage(`{"new":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Represent the old release reaching its activation time while keeping its
	// intended ordering ahead of the new release. Its ID remains pre-reset.
	if _, err := store.db.ExecContext(ctx, `UPDATE config_releases SET effective_at = statement_timestamp() WHERE id = $1::text::bigint`, scheduled.ID); err != nil {
		t.Fatal(err)
	}
	topics := map[string]uint64{configTopic(key): 0}
	if err := store.liveVersions(ctx, topics); err != nil {
		t.Fatal(err)
	}
	before := topics[configTopic(key)]
	if err := store.Configs.ActivateDue(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.liveVersions(ctx, topics); err != nil || topics[configTopic(key)] != before {
		t.Fatalf("a cancelled future release woke watchers: %+v %v", topics, err)
	}
	actual, err := store.Configs.Read(ctx, user.ID, key)
	if err != nil || actual.ID != immediate.ID {
		t.Fatalf("a cancelled future release returned: %+v %v", actual, err)
	}
	if _, err := store.configPublication.Publish(ctx, user, "reset", configs.Publication{
		Key: key, RolloutPercent: 100, Value: json.RawMessage(`{}`),
	}); !errors.Is(err, configs.ErrConflict) {
		t.Fatalf("reused reset idempotency key: %v", err)
	}
}

func TestPostgresConfigPageUsesKeyCursorAndAccountVisibility(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	user := postgresConfigOperator(t, store)
	prefix := rand.Text()
	first, absent, third := prefix+"-a", prefix+"-b", prefix+"-c"
	for _, spec := range []configs.Definition{
		{Key: first, Schema: json.RawMessage(`{"type":"object"}`), DefaultValue: json.RawMessage(`{}`)},
		{Key: absent, Schema: json.RawMessage(`{"type":"object"}`)},
	} {
		if err := store.Configs.Register(ctx, spec); err != nil {
			t.Fatal(err)
		}
	}
	published, err := store.configPublication.Publish(ctx, user, "page-item", configs.Publication{Key: third, RolloutPercent: 100, Value: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	page, err := store.Configs.List(ctx, user.ID, prefix, 2)
	if err != nil || len(page.Items) != 1 || page.Items[0].Key != first || !page.Items[0].Default || page.Next != absent {
		t.Fatalf("cursor did not advance across an invisible key: %+v %v", page, err)
	}
	page, err = store.Configs.List(ctx, user.ID, page.Next, 1)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != published.ID {
		t.Fatalf("second page missed the published key: %+v %v", page, err)
	}
}

func TestPostgresScheduledConfigPublishesRevisionOnce(t *testing.T) {
	entry := testPostgresStore(t)
	ctx := t.Context()
	worker, err := OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	actor := postgresConfigOperator(t, entry)
	key := rand.Text()
	effective := time.Now().Add(time.Hour)
	scheduled, err := entry.configPublication.Publish(ctx, actor, "activation", configs.Publication{
		Key: key, EffectiveAt: &effective, RolloutPercent: 100, Value: json.RawMessage(`{"new":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Configs.Read(ctx, actor.ID, key); !errors.Is(err, configs.ErrNotFound) {
		t.Fatalf("future config is already visible: %v", err)
	}
	if _, err := entry.db.ExecContext(ctx, `UPDATE config_releases SET effective_at = statement_timestamp() WHERE id = $1::text::bigint`, scheduled.ID); err != nil {
		t.Fatal(err)
	}
	topics := map[string]uint64{configTopic(key): 0}
	if err := worker.liveVersions(ctx, topics); err != nil {
		t.Fatal(err)
	}
	want := topics[configTopic(key)] + 1
	done := make(chan error, 2)
	for _, host := range []*Store{entry, worker} {
		go func() { done <- host.Configs.ActivateDue(ctx) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if err := worker.liveVersions(ctx, topics); err != nil || topics[configTopic(key)] != want {
		t.Fatalf("expected one activation revision, got %+v: %v", topics, err)
	}
	actual, err := worker.Configs.Read(ctx, actor.ID, key)
	if err != nil || actual.ID != scheduled.ID {
		t.Fatalf("activated config is missing on the other host: %+v %v", actual, err)
	}
}

func TestPostgresRuntimeSettingsSharedWithoutGameplayNotice(t *testing.T) {
	entry := testPostgresStore(t)
	ctx := t.Context()
	worker, err := OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	operator := postgresConfigOperator(t, entry)
	first, err := entry.setRuntimeSetting(ctx, operator, "runtime-pg-test", matchTicketSeconds, 91)
	if err != nil || first.Value != 91 || first.Revision == "" {
		t.Fatalf("runtime setting write: %+v %v", first, err)
	}
	retried, err := worker.setRuntimeSetting(ctx, operator, "runtime-pg-test", matchTicketSeconds, 91)
	if err != nil || retried != first {
		t.Fatalf("runtime setting retry: %+v %v", retried, err)
	}
	runtime, err := worker.runtimeSettings(ctx)
	if err != nil || runtime[matchTicketSeconds] != first {
		t.Fatalf("cross-host runtime setting: %+v %v", runtime, err)
	}
	topics := map[string]uint64{configTopic(configs.RuntimePrefix + matchTicketSeconds): 0}
	if err := worker.liveVersions(ctx, topics); err != nil || topics[configTopic(configs.RuntimePrefix+matchTicketSeconds)] != 0 {
		t.Fatalf("runtime setting produced a gameplay notice: %+v %v", topics, err)
	}
}
