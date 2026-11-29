package backend

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func TestPostgresAssetLedgerAnnotationsAcrossHosts(t *testing.T) {
	left, right := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	first, second := guestTestHost(t, left, nil), guestTestHost(t, right, nil)
	admin := roomTestSession(t, ctx, left, Admin, "operator")
	operator := roomTestSession(t, ctx, right, Operator, "operator")
	reader := roomTestSession(t, ctx, right, Operator, "operator")
	player := roomTestSession(t, ctx, left, Player, "game")
	createCharacter := func(name string) string {
		t.Helper()
		character, err := left.CreateCharacter(ctx, player.ID, name, "guest-fixture", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return character.ID
	}
	character, other := createCharacter("Annotated asset"), createCharacter("Other character")
	access, _ := tokenHash(admin.AccessToken)
	grantInput := assets.Grant{Currencies: WalletAmounts{GoldCurrency: 73, "ore": 12},
		Item: ItemStack{Key: "token", Quantity: 2}, Reason: "Open ledger annotation fixture"}
	grantKey := rand.Text()
	grant, err := left.assetAdmin.Grant(ctx, admin.Identity, access, character, grantKey, grantInput)
	if err != nil {
		t.Fatal(err)
	}
	original, err := left.CharacterAssetLedger(ctx, character, 0)
	if err != nil || len(original) != 1 || original[0].ReceiptID != grant.ID {
		t.Fatalf("original ledger: %+v, %v", original, err)
	}
	ledgerID := original[0].ID
	inventory, err := left.Inventory(ctx, player.ID, character)
	if err != nil {
		t.Fatal(err)
	}
	annotationPath := func(target string, id uint64) string {
		return "/v1/admin/characters/" + target + "/ledger/" + strconv.FormatUint(id, 10) + "/annotations"
	}
	path := annotationPath(character, ledgerID)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := left.db.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	acl := rand.Text()
	exec(`INSERT INTO operator_acl_templates (template_key, name, description, permissions, revision)
		VALUES ($1,'Ledger read only','','["characters.read"]',$1)`, acl)
	exec(`UPDATE accounts SET operator_acl_key = $1 WHERE id = $2`, acl, reader.ID)
	post := func(host *httptest.Server, target, bearer, key, payload string, status int) assets.LedgerAnnotation {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, host.URL+target, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+bearer)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", key)
		response, err := host.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			body, _ := io.ReadAll(response.Body)
			t.Fatalf("POST %s: got %d want %d: %s", target, response.StatusCode, status, body)
		}
		var result assets.LedgerAnnotation
		if status == http.StatusCreated {
			if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	var page assets.LedgerAnnotationPage
	roomTestRequest(t, ctx, first, http.MethodGet, path, reader.AccessToken, "", http.StatusOK, &page)
	if page.Annotations == nil || len(page.Annotations) != 0 {
		t.Fatalf("new ledger should have an empty annotation array: %+v", page)
	}
	roomTestRequest(t, ctx, first, http.MethodGet, path, player.AccessToken, "", http.StatusForbidden, nil)
	const payload = `{"metadata":{"note":"delivery verified","receipt_code":9007199254740993},"reason":"confirm support ticket"}`
	post(second, path, reader.AccessToken, rand.Text(), payload, http.StatusForbidden)
	post(first, annotationPath(other, ledgerID), operator.AccessToken, rand.Text(), payload, http.StatusNotFound)
	post(first, path, operator.AccessToken, rand.Text(), `{"metadata":[],"reason":"invalid object"}`, http.StatusBadRequest)
	post(first, path, operator.AccessToken, rand.Text(), `{"metadata":{"value":1e50000},"reason":"too large after jsonb expansion"}`, http.StatusBadRequest)
	post(first, path, operator.AccessToken, rand.Text(), `{"metadata":{"note":"\u0000"},"reason":"unsupported JSON text"}`, http.StatusBadRequest)

	type runtimeResult struct {
		annotation assets.LedgerAnnotation
		err        error
	}
	runtimeReplies := make(chan runtimeResult, 2)
	for _, store := range []*Store{left, right} {
		go func() {
			annotation, err := store.AppendAssetLedgerAnnotation(ctx, character, ledgerID, "fulfillment", "proof", json.RawMessage(`{"order":"external-1"}`))
			runtimeReplies <- runtimeResult{annotation, err}
		}()
	}
	firstRuntime, secondRuntime := <-runtimeReplies, <-runtimeReplies
	if firstRuntime.err != nil || secondRuntime.err != nil || firstRuntime.annotation.ID == 0 ||
		firstRuntime.annotation.ID != secondRuntime.annotation.ID || firstRuntime.annotation.AuthorKind != "runtime" {
		t.Fatalf("duplicate runtime write: %+v and %+v", firstRuntime, secondRuntime)
	}
	if _, err := left.AppendAssetLedgerAnnotation(ctx, character, ledgerID, "fulfillment", "proof", json.RawMessage(`{"order":"changed"}`)); !errors.Is(err, ErrConflict) {
		t.Fatalf("runtime request changed payload: %v", err)
	}
	if _, err := right.AppendAssetLedgerAnnotation(ctx, character, ledgerID, "fulfillment", "deep",
		json.RawMessage(`{"deep":`+strings.Repeat("[", 16)+"1"+strings.Repeat("]", 16)+"}")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted oversized depth: %v", err)
	}
	constraint := "ledger_annotation_audit_" + strings.ToLower(rand.Text())
	exec(`ALTER TABLE audit_log ADD CONSTRAINT ` + constraint + ` CHECK (action <> 'append_asset_ledger_annotation') NOT VALID`)
	key := rand.Text()
	post(first, path, operator.AccessToken, key, payload, http.StatusInternalServerError)
	exec(`ALTER TABLE audit_log DROP CONSTRAINT ` + constraint)
	page, err = right.AssetLedgerAnnotations(ctx, character, ledgerID, "", 5)
	if err != nil || len(page.Annotations) != 1 {
		t.Fatalf("audit failure did not roll back annotation: %+v, %v", page, err)
	}
	note := post(second, path, operator.AccessToken, key, payload, http.StatusCreated)
	equivalent := `{"reason":"confirm support ticket","metadata":{"receipt_code":9007199254740993,"note":"delivery verified"}}`
	retried := post(first, path, operator.AccessToken, key, equivalent, http.StatusCreated)
	if note.ID == 0 || note.ID != retried.ID || note.AuthorKind != "operator" ||
		note.AuthorKey != operator.ID || note.LedgerID != ledgerID || !strings.Contains(string(note.Metadata), "9007199254740993") {
		t.Fatalf("operator annotation receipt or precision changed: %+v / %+v", note, retried)
	}
	post(first, path, operator.AccessToken, key, strings.Replace(payload, "confirm support ticket", "different reason", 1), http.StatusConflict)
	var auditCount int
	var auditDetails string
	if err := left.db.QueryRowContext(ctx, `SELECT count(*), coalesce(max(details::text),'')
		FROM audit_log WHERE actor_id = $1 AND action = $2 AND target = $3`,
		operator.ID, assetLedgerAnnotateAction, character).Scan(&auditCount, &auditDetails); err != nil || auditCount != 1 ||
		!strings.Contains(auditDetails, "confirm support ticket") || strings.Contains(auditDetails, "delivery verified") {
		t.Fatalf("audit count %d, payload %s, err %v", auditCount, auditDetails, err)
	}
	roomTestRequest(t, ctx, first, http.MethodGet, path+"?limit=1", reader.AccessToken, "", http.StatusOK, &page)
	if len(page.Annotations) != 1 || page.Annotations[0].ID != note.ID || page.Next == "" {
		t.Fatalf("first annotation page: %+v", page)
	}
	post(second, path, operator.AccessToken, rand.Text(), payload, http.StatusCreated)
	query := "?limit=1&after=" + url.QueryEscape(page.Next)
	var older assets.LedgerAnnotationPage
	roomTestRequest(t, ctx, second, http.MethodGet, path+query, reader.AccessToken, "", http.StatusOK, &older)
	if len(older.Annotations) != 1 || older.Annotations[0].ID != firstRuntime.annotation.ID || older.Next != "" {
		t.Fatalf("append disturbed continuation: %+v", older)
	}
	roomTestRequest(t, ctx, second, http.MethodGet, annotationPath(other, ledgerID)+query, reader.AccessToken, "", http.StatusBadRequest, nil)
	current, err := right.CharacterAssetLedger(ctx, character, 0)
	if err != nil || !reflect.DeepEqual(current, original) {
		t.Fatalf("annotation changed original ledger: %+v, %v", current, err)
	}
	earlier, err := right.CharacterAssetLedger(ctx, character, ledgerID)
	if err != nil || earlier == nil || len(earlier) != 0 {
		t.Fatalf("ledger page crossed its ID boundary: %+v, %v", earlier, err)
	}
	updated, err := right.Inventory(ctx, player.ID, character)
	if err != nil || !reflect.DeepEqual(updated, inventory) {
		t.Fatalf("annotation changed original inventory: %+v, %v", updated, err)
	}
	originalReceipt, err := right.assetAdmin.Grant(ctx, admin.Identity, access, character, grantKey, grantInput)
	if err != nil || !reflect.DeepEqual(originalReceipt, grant) {
		t.Fatalf("annotation changed original grant receipt: %+v, %v", originalReceipt, err)
	}
	exec(`UPDATE accounts SET deletion_requested_at = statement_timestamp() WHERE id = $1`, player.ID)
	if _, err := right.CharacterAssetLedger(ctx, character, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("trusted ledger for a deleting character: %v", err)
	}
	roomTestRequest(t, ctx, first, http.MethodGet, path, reader.AccessToken, "", http.StatusNotFound, nil)
	post(second, path, operator.AccessToken, rand.Text(), payload, http.StatusNotFound)
}
