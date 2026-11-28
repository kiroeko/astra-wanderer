package backend

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestMySQLConfigResetCancelsEarlierSchedule(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	actor := roomTestSession(t, ctx, store, Operator, "operator")
	user := Identity{Account: Account{ID: actor.ID}}
	key := rand.Text()
	spec := ConfigDefinition{Key: key, Schema: json.RawMessage(`{"type":"object"}`), DefaultValue: json.RawMessage(`{}`)}
	if err := store.RegisterConfig(ctx, spec); err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err := store.db.QueryRowContext(ctx, `SELECT UTC_TIMESTAMP(6)`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	future := now.Add(time.Hour)
	scheduled, err := store.publishConfig(ctx, user, "old-schedule", configPublish{
		Key: key, RolloutPercent: 100, EffectiveAt: &future, Value: json.RawMessage(`{"old":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	reset, err := store.resetConfig(ctx, user, "reset", key)
	if err != nil || !reset.Reset {
		t.Fatalf("reset: %+v %v", reset, err)
	}
	immediate, err := store.publishConfig(ctx, user, "post-reset", configPublish{
		Key: key, RolloutPercent: 100, Value: json.RawMessage(`{"new":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Represent the old release reaching its activation time while keeping its
	// intended ordering ahead of the new release. Its ID remains pre-reset.
	if _, err := store.db.ExecContext(ctx, `UPDATE config_releases SET effective_at = UTC_TIMESTAMP(6) WHERE id = ?`, scheduled.ID); err != nil {
		t.Fatal(err)
	}
	topics := map[string]uint64{configTopic(key): 0}
	if err := store.liveVersions(ctx, topics); err != nil {
		t.Fatal(err)
	}
	before := topics[configTopic(key)]
	if err := store.activateConfigNotices(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.liveVersions(ctx, topics); err != nil || topics[configTopic(key)] != before {
		t.Fatalf("a cancelled future release woke watchers: %+v %v", topics, err)
	}
	actual, err := store.ReadConfig(ctx, user.ID, key)
	if err != nil || actual.ID != immediate.ID {
		t.Fatalf("a cancelled future release returned: %+v %v", actual, err)
	}
	if _, err := store.publishConfig(ctx, user, "reset", configPublish{
		Key: key, RolloutPercent: 100, Value: json.RawMessage(`{}`),
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("reused reset idempotency key: %v", err)
	}
}

func TestMySQLConfigPageUsesKeyCursorAndAccountVisibility(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	actor := roomTestSession(t, ctx, store, Operator, "operator")
	user := Identity{Account: Account{ID: actor.ID}}
	prefix := rand.Text()
	first, absent, third := prefix+"-a", prefix+"-b", prefix+"-c"
	for _, spec := range []ConfigDefinition{
		{Key: first, Schema: json.RawMessage(`{"type":"object"}`), DefaultValue: json.RawMessage(`{}`)},
		{Key: absent, Schema: json.RawMessage(`{"type":"object"}`)},
	} {
		if err := store.RegisterConfig(ctx, spec); err != nil {
			t.Fatal(err)
		}
	}
	published, err := store.publishConfig(ctx, user, "page-item", configPublish{Key: third, RolloutPercent: 100, Value: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	page, err := store.ReadConfigPage(ctx, user.ID, prefix, 2)
	if err != nil || len(page.Items) != 1 || page.Items[0].Key != first || !page.Items[0].Default || page.Next != absent {
		t.Fatalf("cursor did not advance across an invisible key: %+v %v", page, err)
	}
	page, err = store.ReadConfigPage(ctx, user.ID, page.Next, 1)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != published.ID {
		t.Fatalf("second page missed the published key: %+v %v", page, err)
	}
}
