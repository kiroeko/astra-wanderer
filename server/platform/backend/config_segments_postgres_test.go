package backend

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

func TestPostgresTargetedConfigRolloutAndFallback(t *testing.T) {
	entry, worker, unregistered := testPostgresStore(t), testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	actor := postgresConfigOperator(t, entry)
	segment := configGuestSegment()
	for _, store := range []*Store{entry, worker} {
		if err := store.Configs.RegisterSegments(ctx, []configs.SegmentDefinition{segment}); err != nil {
			t.Fatal(err)
		}
	}
	host := guestTestHost(t, worker, enableGuestFixture)
	inside := startGuestFixture(t, ctx, host, guestTestKey(), "First guest")
	outsideBucket := startGuestFixture(t, ctx, host, guestTestKey(), "Second guest")
	registered := roomTestSession(t, ctx, entry, Player, "game")
	// Choose a real segment member on each side of a stable rollout boundary.
	bucket := func(key, id string) int {
		hash := sha256.Sum256([]byte(key + ":" + id))
		return int(binary.BigEndian.Uint64(hash[:8]) % 100)
	}
	var key string
	var rollout int
	for range 64 {
		key = rand.Text()
		first, second := bucket(key, inside.ID), bucket(key, outsideBucket.ID)
		if first < second {
			rollout = first + 1
			break
		}
	}
	if rollout == 0 {
		t.Fatal("could not create a rollout fixture with distinct buckets")
	}
	global, err := entry.configPublication.Publish(ctx, actor, "global", configs.Publication{
		Key: key, RolloutPercent: 100, Value: json.RawMessage(`{"global":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	input := configs.Publication{Key: key, SegmentID: segment.ID, RolloutPercent: rollout, Value: json.RawMessage(`{"guest":true}`)}
	targeted, err := entry.configPublication.Publish(ctx, actor, "targeted", input)
	if err != nil || targeted.SegmentID != segment.ID {
		t.Fatalf("published targeted config: %+v, %v", targeted, err)
	}
	assertEffective := func(store *Store, account, want string) {
		t.Helper()
		actual, err := store.Configs.Read(ctx, account, key)
		if err != nil || actual.ID != want || actual.SegmentID != "" {
			t.Fatalf("unexpected effective release for %s: %+v, %v", account, actual, err)
		}
	}
	for _, store := range []*Store{entry, worker} {
		assertEffective(store, inside.ID, targeted.ID)
		assertEffective(store, outsideBucket.ID, global.ID)
		assertEffective(store, registered.ID, global.ID)
	}
	assertEffective(unregistered, inside.ID, global.ID)
	resolved, err := InTx(ctx, worker, func(tx *sql.Tx) (configs.Release, error) {
		return worker.Configs.ReadTx(ctx, tx, inside.ID, key)
	})
	if err != nil || resolved.ID != targeted.ID || resolved.SegmentID != "" {
		t.Fatalf("gameplay transaction did not resolve the proper projection: %+v, %v", resolved, err)
	}
	if saved, err := unregistered.configPublication.Publish(ctx, actor, "targeted", input); err != nil || saved.ID != targeted.ID || saved.SegmentID != segment.ID {
		t.Fatalf("retry without local registration lost its original committed result: %+v, %v", saved, err)
	}
	if _, err := unregistered.configPublication.Publish(ctx, actor, "unknown-here", input); !errors.Is(err, configs.ErrInvalid) {
		t.Fatalf("host lacking the audience accepted a new release: %v", err)
	}
	changed := input
	changed.SegmentID = ""
	if _, err := worker.configPublication.Publish(ctx, actor, "targeted", changed); !errors.Is(err, configs.ErrConflict) {
		t.Fatalf("changing the audience reused an existing request key: %v", err)
	}
	if _, err := worker.configPublication.Publish(ctx, actor, "runtime-targeted", configs.Publication{
		Key: configs.RuntimePrefix + matchTicketSeconds, SegmentID: segment.ID, RolloutPercent: 100, Value: json.RawMessage(`{"value":91}`),
	}); !errors.Is(err, configs.ErrInvalid) {
		t.Fatalf("runtime settings accepted an audience: %v", err)
	}

	operator := roomTestSession(t, ctx, worker, Operator, "operator")
	var history []configs.Release
	roomTestRequest(t, ctx, host, http.MethodGet, "/v1/admin/configs", operator.AccessToken, "", http.StatusOK, &history)
	var found bool
	for _, release := range history {
		found = found || release.ID == targeted.ID && release.SegmentID == segment.ID
	}
	var audited string
	if err := entry.db.QueryRowContext(ctx, `SELECT details->>'segment_id' FROM audit_log
		WHERE action = 'publish_config' AND target = $1 AND details->>'id' = $2`, key, targeted.ID).Scan(&audited); err != nil ||
		audited != segment.ID || !found {
		t.Fatalf("operator history or audit omitted the segment: %t, %q, %v", found, audited, err)
	}
	var effective map[string]json.RawMessage
	roomTestRequest(t, ctx, host, http.MethodGet, "/v1/configs/"+key, inside.AccessToken, "", http.StatusOK, &effective)
	if effective["segment_id"] != nil || string(effective["id"]) != `"`+targeted.ID+`"` {
		t.Fatalf("wrong player response to a targeted release: %v", effective)
	}
	var page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	roomTestRequest(t, ctx, host, http.MethodGet, "/v1/configs?after="+key[:len(key)-1]+"&limit=1",
		inside.AccessToken, "", http.StatusOK, &page)
	if len(page.Items) != 1 || page.Items[0]["segment_id"] != nil || string(page.Items[0]["id"]) != `"`+targeted.ID+`"` {
		t.Fatalf("wrong player config page projection: %+v", page.Items)
	}

	broken := configs.SegmentDefinition{
		ID: "config-broken-" + strings.ToLower(rand.Text()), Description: "Rule error fixture",
		Predicate: "1 / (length(a.display_name) - length(a.display_name)) = 0",
	}
	if err := entry.Configs.RegisterSegments(ctx, []configs.SegmentDefinition{broken}); err != nil {
		t.Fatal(err)
	}
	if _, err := entry.configPublication.Publish(ctx, actor, "faulty-rule", configs.Publication{
		Key: key, SegmentID: broken.ID, RolloutPercent: 100, Value: json.RawMessage(`{"broken":true}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Configs.Read(ctx, inside.ID, key); SQLState(err) != "22012" {
		t.Fatalf("rule evaluation error was masked as a fallback: %v", err)
	}
}

func TestPostgresScheduledTargetedConfigStreamAndReset(t *testing.T) {
	entry, worker := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	actor := postgresConfigOperator(t, entry)
	segment := configGuestSegment()
	for _, store := range []*Store{entry, worker} {
		if err := store.Configs.RegisterSegments(ctx, []configs.SegmentDefinition{segment}); err != nil {
			t.Fatal(err)
		}
	}
	key := rand.Text()
	if err := entry.Configs.Register(ctx, configs.Definition{
		Key: key, Schema: json.RawMessage(`{"type":"object"}`), DefaultValue: json.RawMessage(`{"default":true}`),
	}); err != nil {
		t.Fatal(err)
	}
	global, err := entry.configPublication.Publish(ctx, actor, "initial", configs.Publication{
		Key: key, RolloutPercent: 100, Value: json.RawMessage(`{"global":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var future time.Time
	if err := entry.db.QueryRowContext(ctx, `SELECT statement_timestamp() + INTERVAL '1 hour'`).Scan(&future); err != nil {
		t.Fatal(err)
	}
	scheduledInput := configs.Publication{Key: key, SegmentID: segment.ID, RolloutPercent: 100, EffectiveAt: &future,
		Value: json.RawMessage(`{"guest_only":true}`)}
	scheduled, err := entry.configPublication.Publish(ctx, actor, "scheduled-segment", scheduledInput)
	if err != nil {
		t.Fatal(err)
	}

	host := guestTestHost(t, worker, enableGuestFixture)
	guestKey := guestTestKey()
	guest := startGuestFixture(t, ctx, host, guestKey, "Will register")
	registered := roomTestSession(t, ctx, entry, Player, "game")
	open := func(user Session) *bufio.Reader {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+"/v1/live/configs?key="+key, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+user.AccessToken)
		resp, err := host.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("config SSE returned HTTP %d (%v)", resp.StatusCode, resp.Header)
		}
		return bufio.NewReader(resp.Body)
	}
	expect := func(stream *bufio.Reader, id string, snapshot, defaulted bool) {
		t.Helper()
		var raw json.RawMessage
		readPresenceEvent(t, stream, "config", &raw)
		var update configUpdate
		if err := json.Unmarshal(raw, &update); err != nil || bytes.Contains(raw, []byte(`"segment_id"`)) ||
			update.Key != key || update.Snapshot != snapshot || update.Release == nil || update.Release.ID != id || update.Release.Default != defaulted {
			t.Fatalf("configuration stream sent the wrong projection: %s (%v)", raw, err)
		}
	}
	guestStream, registeredStream := open(guest), open(registered)
	expect(guestStream, global.ID, true, false)
	expect(registeredStream, global.ID, true, false)
	activate := func(id string) {
		t.Helper()
		if _, err := entry.db.ExecContext(ctx, `UPDATE config_releases SET effective_at = statement_timestamp() WHERE id = $1::text::bigint`, id); err != nil {
			t.Fatal(err)
		}
		if err := host.Config.Handler.(*API).pollLive(ctx); err != nil {
			t.Fatal(err)
		}
	}
	activate(scheduled.ID)
	expect(guestStream, scheduled.ID, false, false)
	// Real account upgrade moves the same ID out of the cohort on its next read.
	if _, err := entry.upgradeGuest(ctx, guest.Identity, guestKey, strings.ToLower(rand.Text())+"@example.test", rand.Text()); err != nil {
		t.Fatal(err)
	}
	var current configs.Release
	roomTestRequest(t, ctx, host, http.MethodGet, "/v1/configs/"+key, guest.AccessToken, "", http.StatusOK, &current)
	if current.ID != global.ID || current.SegmentID != "" {
		t.Fatalf("next fetch did not resolve the changed membership: %+v", current)
	}

	canceled, err := entry.configPublication.Publish(ctx, actor, "later-segment", scheduledInput)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.configPublication.Reset(ctx, actor, "reset-targets", key); err != nil {
		t.Fatal(err)
	}
	var pending bool
	if err := entry.db.QueryRowContext(ctx, `SELECT notice_pending FROM config_releases WHERE id = $1::text::bigint`, canceled.ID).Scan(&pending); err != nil || pending {
		t.Fatalf("reset did not cancel the targeted schedule notification: %t (%v)", pending, err)
	}
	activate(canceled.ID)
	expect(guestStream, "", false, true)
	// This is also the first change on the registered player's stream; a
	// mistakenly leaked segment release would arrive first and fail this check.
	expect(registeredStream, "", false, true)
	remainingGuest := startGuestFixture(t, ctx, host, guestTestKey(), "Still a guest")
	for _, account := range []Session{guest, registered, remainingGuest} {
		release, err := worker.Configs.Read(ctx, account.ID, key)
		if err != nil || !release.Default || release.ID != "" {
			t.Fatalf("reset left an effective published release: %+v (%v)", release, err)
		}
	}
}

func configGuestSegment() configs.SegmentDefinition {
	return configs.SegmentDefinition{ID: "config-guests-" + strings.ToLower(rand.Text()), Description: "Guests", Predicate: "a.guest"}
}
