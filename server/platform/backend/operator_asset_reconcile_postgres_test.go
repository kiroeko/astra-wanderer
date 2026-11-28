package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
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
	grant, err := left.grantAssets(ctx, admin.Identity, character, rand.Text(), AssetGrant{
		Gold: 15, Item: ItemStack{Key: "ore", Quantity: 4}, Reason: "Seed original assets",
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
	read := func(server *httptest.Server, character string) assetReconciliationReport {
		t.Helper()
		var report assetReconciliationReport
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
	exec(`UPDATE wallets SET gold = 41 WHERE character_id = $1`, character)
	exec(`UPDATE item_stacks SET quantity = 2 WHERE character_id = $1 AND item_key = 'ore'`, character)
	exec(`DELETE FROM item_stacks WHERE character_id = $1 AND item_key = 'crystal'`, character)
	report := read(second, character)
	want := []assetReconciliationDifference{{"", "41", "22"}, {"crystal", "0", "3"}, {"ore", "2", "4"}}
	if report.Status != "drift" || !report.Repairable || report.Revision == before.Revision ||
		!slices.Equal(report.Differences, want) || len(report.Issues) != 0 {
		t.Fatalf("unexpected drift report: %+v", report)
	}
	var group struct {
		Characters []assetReconciliationReport `json:"characters"`
	}
	guestTestRequest(t, ctx, first, "GET", accountPath, reader.AccessToken, nil, http.StatusOK, &group)
	if len(group.Characters) != 2 ||
		!slices.ContainsFunc(group.Characters, func(c assetReconciliationReport) bool { return c.Revision == report.Revision }) ||
		!slices.ContainsFunc(group.Characters, func(c assetReconciliationReport) bool { return c.CharacterID == clean && c.Status == "balanced" }) {
		t.Fatalf("account-level report mixed characters or snapshots: %+v", group)
	}

	key := rand.Text()
	const reason = "Restore inventory to posted receipts"
	post := func(server *httptest.Server, bearer, revision, why, requestKey string, status int, out any) {
		t.Helper()
		sendAssetReconciliation(t, ctx, server, bearer, path, revision, why, requestKey, status, out)
	}
	post(second, reader.AccessToken, report.Revision, reason, key, http.StatusForbidden, nil)
	if _, err := right.grantAssets(ctx, admin.Identity, character, rand.Text(), AssetGrant{
		Gold: 5, Reason: "Change ledger after preview",
	}); err != nil {
		t.Fatal(err)
	}
	post(first, admin.AccessToken, report.Revision, reason, key, http.StatusConflict, nil)
	report = read(first, character)
	var applied, replay assetReconciliationReceipt
	post(second, admin.AccessToken, report.Revision, reason, key, http.StatusOK, &applied)
	post(first, admin.AccessToken, report.Revision, reason, key, http.StatusOK, &replay)
	if applied != replay || applied != (assetReconciliationReceipt{player.ID, character, 3}) {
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

	// Keep the grant receipt but remove its ledger row to model a damaged
	// backup. The later grant still supplies gold evidence for this character.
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
	exec(`INSERT INTO asset_ledger(character_id, source, receipt_id, gold_delta, item_key, item_delta)
		VALUES ($1, 'fixture', 'out-of-range', 1000000000000, '', 0)`, character)
	if oversized := read(first, character); oversized.Repairable ||
		!slices.Contains(oversized.Issues, "ledger_value_out_of_bounds") {
		t.Fatalf("rebuild accepted an unrepresentable projection: %+v", oversized)
	}
}

func sendAssetReconciliation(t *testing.T, ctx context.Context, server *httptest.Server, bearer, path, revision, reason, key string, want int, output any) {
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
