package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
)

func TestPostgresOperatorAssetReconciliation(t *testing.T) {
	left, right := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	first, second := guestTestHost(t, left, nil), guestTestHost(t, right, nil)
	admin := roomTestSession(t, ctx, left, Admin, "operator")
	reader := roomTestSession(t, ctx, left, Operator, "operator")
	moderator := roomTestSession(t, ctx, left, Moderator, "operator")
	player := roomTestSession(t, ctx, left, Player, "game")
	create := func(name string) string {
		t.Helper()
		character, err := left.CreateCharacter(ctx, player.ID, name, "guest-fixture", json.RawMessage(`{"level":1}`))
		if err != nil {
			t.Fatal(err)
		}
		return character.ID
	}
	character, clean := create("Reconciliation target"), create("Untouched character")
	access, _ := tokenHash(admin.AccessToken)
	grant, err := left.assetAdmin.Grant(ctx, admin.Identity, access, character, rand.Text(), assets.Grant{
		Currencies: WalletAmounts{GoldCurrency: 15, "ore": 6}, Item: ItemStack{Key: "ore", Quantity: 4},
		Reason: "Seed original assets",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := left.ApplyRoomReward(ctx, RoomReward{
		ID: rand.Text(), Source: "custom-room", Room: rand.Text(), Mode: "guest-fixture", Epoch: 1, Tick: 1,
		Characters: []string{character}, Gold: 7, Item: ItemStack{Key: "crystal", Quantity: 3}, OccurredAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := left.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := "/v1/admin/characters/" + character + "/reconciliation"
	accountPath := "/v1/admin/accounts/" + player.ID + "/reconciliation"
	read := func(server *httptest.Server, character string) assets.ReconciliationReport {
		t.Helper()
		var report assets.ReconciliationReport
		guestTestRequest(t, ctx, server, "GET", "/v1/admin/characters/"+character+"/reconciliation", reader.AccessToken, nil, http.StatusOK, &report)
		return report
	}

	guestTestRequest(t, ctx, first, "GET", path, player.AccessToken, nil, http.StatusForbidden, nil)
	guestTestRequest(t, ctx, first, "GET", accountPath, moderator.AccessToken, nil, http.StatusForbidden, nil)
	guestTestRequest(t, ctx, first, "GET", "/v1/admin/accounts/nonexistent-account/reconciliation", reader.AccessToken, nil, http.StatusNotFound, nil)
	before := read(first, character)
	if before.Status != "balanced" || before.Repairable || len(before.Issues) != 0 || len(before.Differences) != 0 {
		t.Fatalf("valid grant and room reward did not balance: %+v", before)
	}
	exec(`UPDATE wallets SET balance = 41 WHERE character_id = $1 AND currency_key = 'gold'`, character)
	exec(`DELETE FROM wallets WHERE character_id = $1 AND currency_key = 'ore'`, character)
	exec(`UPDATE item_stacks SET quantity = 2 WHERE character_id = $1 AND item_key = 'ore'`, character)
	exec(`DELETE FROM item_stacks WHERE character_id = $1 AND item_key = 'crystal'`, character)
	report := read(second, character)
	want := []assets.ReconciliationDifference{
		{Kind: "currency", Asset: GoldCurrency, Actual: "41", Expected: "22"},
		{Kind: "currency", Asset: "ore", Actual: "0", Expected: "6"},
		{Kind: "item", Asset: "crystal", Actual: "0", Expected: "3"},
		{Kind: "item", Asset: "ore", Actual: "2", Expected: "4"},
	}
	if report.Status != "drift" || !report.Repairable || report.Revision == before.Revision ||
		!slices.Equal(report.Differences, want) || len(report.Issues) != 0 {
		t.Fatalf("unexpected drift report: %+v", report)
	}
	var group struct {
		Characters []assets.ReconciliationReport `json:"characters"`
	}
	guestTestRequest(t, ctx, first, "GET", accountPath, reader.AccessToken, nil, http.StatusOK, &group)
	if len(group.Characters) != 2 ||
		!slices.ContainsFunc(group.Characters, func(c assets.ReconciliationReport) bool { return c.Revision == report.Revision }) ||
		!slices.ContainsFunc(group.Characters, func(c assets.ReconciliationReport) bool { return c.CharacterID == clean && c.Status == "balanced" }) {
		t.Fatalf("account-level report mixed characters or snapshots: %+v", group)
	}

	key := rand.Text()
	const reason = "Restore inventory to posted receipts"
	post := func(server *httptest.Server, bearer, revision, why, requestKey string, status int, out any) {
		t.Helper()
		sendAssetReconciliation(t, ctx, server, bearer, path, revision, why, requestKey, status, out)
	}
	post(second, reader.AccessToken, report.Revision, reason, key, http.StatusForbidden, nil)
	writer, err := right.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, _, err := economyapp.LockCharacterOwners(ctx, writer, []string{character}); err != nil {
		t.Fatal(err)
	}
	var writerPID int
	if err := writer.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	if _, err := applyWalletAndRecord(ctx, writer, character, "fixture", rand.Text(), WalletAmounts{GoldCurrency: 5}); err != nil {
		t.Fatal(err)
	}
	staleRequest := newAssetReconciliationRequest(t, ctx, first, admin.AccessToken, path, report.Revision, reason, key)
	type staleResult struct {
		status int
		err    error
	}
	staleDone := make(chan staleResult, 1)
	go func() {
		response, err := first.Client().Do(staleRequest)
		if err != nil {
			staleDone <- staleResult{err: err}
			return
		}
		response.Body.Close()
		staleDone <- staleResult{status: response.StatusCode}
	}()
	for {
		var waiting bool
		if err := left.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE $1 = ANY(pg_blocking_pids(pid)))`, writerPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case result := <-staleDone:
			t.Fatalf("reconciliation did not wait on the wallet writer: %+v", result)
		case <-ctx.Done():
			t.Fatal("reconciliation never reached the writer lock")
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-staleDone:
		if result.err != nil || result.status != http.StatusConflict {
			t.Fatalf("stale reconciliation returned %+v", result)
		}
	case <-ctx.Done():
		t.Fatal("reconciliation did not recheck its revision after the writer committed")
	}
	report = read(first, character)
	// The audit is written after restoring the balances. Reject it for this
	// target to check that both asset writes and the retry receipt roll back.
	constraint := "reconciliation_audit_failure_" + strings.ToLower(rand.Text())
	exec(fmt.Sprintf("ALTER TABLE audit_log ADD CONSTRAINT %s CHECK (action <> 'reconcile_character_assets' OR target <> '%s') NOT VALID", constraint, character))
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := left.db.ExecContext(cleanup, "ALTER TABLE audit_log DROP CONSTRAINT IF EXISTS "+constraint); err != nil {
			t.Errorf("remove reconciliation audit fixture: %v", err)
		}
	})
	post(second, admin.AccessToken, report.Revision, reason, key, http.StatusInternalServerError, nil)
	if rolledBack := read(first, character); rolledBack.Revision != report.Revision ||
		!slices.Equal(rolledBack.Differences, report.Differences) {
		t.Fatalf("failed audit left repaired balances: before=%+v after=%+v", report, rolledBack)
	}
	var failedReceipts int
	if err := left.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM operator_mutation_receipts WHERE actor_id = $1 AND request_key = $2",
		admin.ID, key).Scan(&failedReceipts); err != nil || failedReceipts != 0 {
		t.Fatalf("failed audit left a retry receipt: %d, %v", failedReceipts, err)
	}
	exec("ALTER TABLE audit_log DROP CONSTRAINT " + constraint)

	var applied, replay assetReconciliationReceipt
	post(second, admin.AccessToken, report.Revision, reason, key, http.StatusOK, &applied)
	post(first, admin.AccessToken, report.Revision, reason, key, http.StatusOK, &replay)
	if applied != replay || applied != (assetReconciliationReceipt{player.ID, character, 4}) {
		t.Fatalf("invalid reconciliation receipt: %+v, replay %+v", applied, replay)
	}
	post(first, admin.AccessToken, report.Revision, "Changed reason", key, http.StatusConflict, nil)
	after := read(second, character)
	if after.Status != "balanced" || after.Repairable || len(after.Differences) != 0 || after.Revision == report.Revision {
		t.Fatalf("repair failed to balance, or altered ledger totals: %+v", after)
	}
	var ledgerRows, audits int
	var auditDetails []byte
	if err := left.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM asset_ledger WHERE character_id = $1`, character).Scan(&ledgerRows); err != nil || ledgerRows != 3 {
		t.Fatalf("rebuilding balances touched the ledger: %d, %v", ledgerRows, err)
	}
	if err := right.db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(details::text)::bytea FROM audit_log
		WHERE target = $1 AND action = 'reconcile_character_assets'`, character).Scan(&audits, &auditDetails); err != nil || audits != 1 ||
		!bytes.Contains(auditDetails, []byte(reason)) || !bytes.Contains(auditDetails, []byte(`"actual": "46"`)) {
		t.Fatalf("reconciliation did not write a single before/after audit: %d %s, %v", audits, auditDetails, err)
	}

	exec(`UPDATE operator_grants SET currency_deltas = currency_deltas || '{"ore": 7}' WHERE id = $1`, grant.ID)
	damagedGrant := read(first, character)
	if damagedGrant.Status != "unverified" || damagedGrant.Repairable || len(damagedGrant.Differences) != 0 ||
		!slices.Contains(damagedGrant.Issues, "grant_evidence") {
		t.Fatalf("a matching projection hid a changed independent currency receipt: %+v", damagedGrant)
	}
	exec(`UPDATE operator_grants SET currency_deltas = currency_deltas || '{"ore": 6}' WHERE id = $1`, grant.ID)

	// Keep the grant receipt but remove its ledger row to model a damaged
	// backup. The later events still supply gold evidence for this character.
	exec(`DELETE FROM asset_ledger WHERE character_id = $1 AND source = 'grant' AND receipt_id = $2`, character, grant.ID)
	unverified := read(second, character)
	if unverified.Status != "unverified" || unverified.Repairable ||
		!slices.Contains(unverified.Issues, "grant_evidence") || !slices.Contains(unverified.Issues, "balance_without_ledger") {
		t.Fatalf("missing independent receipt evidence allowed reconciliation: %+v", unverified)
	}
	var denied struct {
		Code string `json:"code"`
	}
	post(first, admin.AccessToken, unverified.Revision, reason, rand.Text(), http.StatusConflict, &denied)
	if denied.Code != "asset_reconciliation_unavailable" {
		t.Fatalf("wrong refusal for damaged ledger: %s", denied.Code)
	}
	exec(`WITH event AS (
		INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
		VALUES ($1, 'fixture', 'out-of-range', 1, '', 0) RETURNING id
	) INSERT INTO asset_ledger_wallet_deltas (ledger_id, currency_key, delta)
	SELECT id, 'gold', $2 FROM event`, character, maxWalletBalance)
	if oversized := read(first, character); oversized.Repairable ||
		!slices.Contains(oversized.Issues, "ledger_value_out_of_bounds") {
		t.Fatalf("rebuild accepted an unrepresentable projection: %+v", oversized)
	}
	exec(`INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
		VALUES ($1, 'fixture', 'malformed', 1, '', 0)`, clean)
	if malformed := read(second, clean); malformed.Status != "unverified" ||
		!slices.Equal(malformed.Issues, []string{"malformed_ledger"}) || len(malformed.Differences) != 0 {
		t.Fatalf("an empty projection hid a ledger event with missing lines: %+v", malformed)
	}
	exec(`DELETE FROM asset_ledger WHERE character_id = $1 AND receipt_id = 'malformed'`, clean)
	exec(`WITH event AS (
		INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
		VALUES ($1, 'fixture', 'over-quota', $2::int, '', 0) RETURNING id
	) INSERT INTO asset_ledger_wallet_deltas (ledger_id, currency_key, delta)
	SELECT id, 'coin-' || number, 1 FROM event CROSS JOIN generate_series(1, $2::int) number`, clean, maxWalletCurrencies)
	if overQuota := read(second, clean); overQuota.Repairable || len(overQuota.Differences) != maxWalletCurrencies ||
		!slices.Equal(overQuota.Issues, []string{"ledger_value_out_of_bounds"}) {
		t.Fatalf("repair would leave no reserved wallet slot for gold: %+v", overQuota)
	}
}

func TestPostgresReconciliationChecksMultiUpdateEvidence(t *testing.T) {
	store := testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	host := guestTestHost(t, store, nil)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	character, err := store.CreateCharacter(ctx, player.ID, "Mixed currency receipts", "guest-fixture", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	seed, spent := rand.Text(), rand.Text()
	for _, command := range []MultiUpdateRequest{
		{RequestKey: seed, Wallets: []WalletUpdate{
			{CharacterID: character.ID, Currency: GoldCurrency, Delta: 2},
			{CharacterID: character.ID, Currency: "shard", Delta: 5},
		}},
		{RequestKey: spent, Wallets: []WalletUpdate{{CharacterID: character.ID, Currency: "shard", Delta: -5}}},
	} {
		if _, err := store.MultiUpdate(ctx, command); err != nil {
			t.Fatal(err)
		}
	}
	path := "/v1/admin/characters/" + character.ID + "/reconciliation"
	read := func() assets.ReconciliationReport {
		t.Helper()
		var report assets.ReconciliationReport
		guestTestRequest(t, ctx, host, "GET", path, admin.AccessToken, nil, http.StatusOK, &report)
		return report
	}
	if balanced := read(); balanced.Status != "balanced" || len(balanced.Issues) != 0 {
		t.Fatalf("valid mixed wallet changes did not balance: %+v", balanced)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO wallets (character_id, currency_key, balance) VALUES ($1, 'shard', 1)`, character.ID)
	drift := read()
	if !drift.Repairable ||
		!slices.Equal(drift.Differences, []assets.ReconciliationDifference{{Kind: "currency", Asset: "shard", Actual: "1", Expected: "0"}}) {
		t.Fatalf("unexpected projection for a fully spent currency: %+v", drift)
	}
	sendAssetReconciliation(t, ctx, host, admin.AccessToken, path, drift.Revision, "Remove the incorrect balance",
		rand.Text(), http.StatusOK, nil)
	held, err := assets.ReadWallet(ctx, store.db, character.ID)
	if err != nil || len(held) != 1 || held[GoldCurrency] != 2 {
		t.Fatalf("a zero-balance repair left a currency row: %+v (%v)", held, err)
	}

	exec(`UPDATE multi_update_receipts
		SET response_data = jsonb_set(response_data, '{result,wallets,0,current}', '"invalid"'::jsonb)
		WHERE request_key = $1`, seed)
	badReceipt := read()
	if badReceipt.Status != "unverified" || len(badReceipt.Differences) != 0 ||
		!slices.Equal(badReceipt.Issues, []string{"multi_update_evidence"}) {
		t.Fatalf("bad MultiUpdate evidence should be reported without changing correct balances: %+v", badReceipt)
	}
	exec(`UPDATE multi_update_receipts
		SET response_data = jsonb_set(response_data, '{result,wallets,0,current}', '"2"'::jsonb)
		WHERE request_key = $1`, seed)
	exec(`DELETE FROM asset_ledger_wallet_deltas d USING asset_ledger l
		WHERE d.ledger_id = l.id AND d.currency_key = 'shard' AND l.character_id = $1 AND l.receipt_id = $2`, character.ID, seed)
	partial := read()
	if partial.Repairable || !slices.Contains(partial.Issues, "malformed_ledger") ||
		!slices.Contains(partial.Issues, "multi_update_evidence") {
		t.Fatalf("partial wallet event escaped reconciliation: %+v", partial)
	}
	exec(`INSERT INTO asset_ledger_wallet_deltas (ledger_id, currency_key, delta)
		SELECT id, 'shard', 5 FROM asset_ledger WHERE character_id = $1 AND receipt_id = $2`, character.ID, seed)
	exec(`DELETE FROM asset_ledger WHERE character_id = $1 AND receipt_id = $2`, character.ID, spent)
	missing := read()
	if missing.Repairable || !slices.Equal(missing.Issues, []string{"multi_update_evidence"}) {
		t.Fatalf("retained receipt for a missing wallet event did not block repair: %+v", missing)
	}
	exec(`WITH event AS (
		INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
		VALUES ($1, 'multi-update', $2, 1, '', 0) RETURNING id
	) INSERT INTO asset_ledger_wallet_deltas (ledger_id, currency_key, delta)
	SELECT id, 'shard', -5 FROM event`, character.ID, spent)
	exec(`DELETE FROM multi_update_receipts WHERE request_key = $1`, seed)
	unproven := read()
	if unproven.Repairable || len(unproven.Differences) != 0 ||
		!slices.Equal(unproven.Issues, []string{"multi_update_evidence"}) {
		t.Fatalf("wallet event missing its retained receipt did not block repair: %+v", unproven)
	}
}

func sendAssetReconciliation(t *testing.T, ctx context.Context, server *httptest.Server, bearer, path, revision, reason, key string, want int, output any) {
	t.Helper()
	req := newAssetReconciliationRequest(t, ctx, server, bearer, path, revision, reason, key)
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("reconciliation returned %d, want %d: %s", response.StatusCode, want, data)
	}
	if output != nil {
		if err := json.NewDecoder(response.Body).Decode(output); err != nil {
			t.Fatal(err)
		}
	}
}

func newAssetReconciliationRequest(t *testing.T, ctx context.Context, server *httptest.Server, bearer, path, revision, reason, key string) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]string{"revision": revision, "reason": reason})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	return req
}
