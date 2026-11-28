package backend

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPostgresOperatorAccountExportAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	admin := roomTestSession(t, ctx, first, Admin, "operator")
	operator := roomTestSession(t, ctx, first, Operator, "operator")
	player := roomTestSession(t, ctx, first, Player, "game")
	peer := accountPurgeTestCharacter(t, first, "Unrelated export data")
	character, err := first.CreateCharacter(ctx, player.ID, "My archive character", "vanguard", json.RawMessage(`{"level":2}`))
	if err != nil {
		t.Fatal(err)
	}
	left, right := operatorTestHost(t, first, nil), operatorTestHost(t, second, nil)
	path := "/v1/admin/accounts/" + player.ID + "/export"
	const reason = "Player requested a copy"
	body := map[string]string{"reason": reason}
	guestTestRequest(t, ctx, right, http.MethodPost, path, operator.AccessToken, body, http.StatusForbidden, nil)
	guestTestRequest(t, ctx, right, http.MethodPost, path, player.AccessToken, body, http.StatusForbidden, nil)
	guestTestRequest(t, ctx, right, http.MethodPost, path, admin.AccessToken, map[string]string{"reason": " "}, http.StatusBadRequest, nil)
	guestTestRequest(t, ctx, right, http.MethodPost, "/v1/admin/accounts/"+operator.ID+"/export", admin.AccessToken, body, http.StatusForbidden, nil)

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(`{"reason":"`+reason+`"}`))
	req.Header.Set("Authorization", "Bearer "+admin.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	right.Config.Handler.ServeHTTP(response, req)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
		response.Header().Get("Content-Disposition") != `attachment; filename="astra-account-v1.json"` {
		t.Fatalf("export response: %d %v", response.Code, response.Header())
	}
	var archive AccountExport
	if err := json.Unmarshal(response.Body.Bytes(), &archive); err != nil {
		t.Fatal(err)
	}
	if archive.FormatVersion != 1 || archive.Account.ID != player.ID || len(archive.Characters) != 1 ||
		!bytes.Contains(archive.Characters[0], []byte(character.ID)) || bytes.Contains(response.Body.Bytes(), []byte(peer.ID)) ||
		bytes.Contains(response.Body.Bytes(), []byte(player.AccessToken)) {
		t.Fatal("archive included data outside the requested account or lost the player's own data")
	}
	audit, err := first.auditHistory(ctx, auditFilter{Actor: admin.ID, Action: "export_player_account", Target: player.ID, Limit: 10})
	if err != nil || len(audit) != 1 {
		t.Fatalf("successful export audit count: %d (%v)", len(audit), err)
	}
	var data map[string]any
	if err := json.Unmarshal(audit[0].Details, &data); err != nil || len(data) != 2 || data["reason"] != reason ||
		data["format_version"] != float64(1) {
		t.Fatalf("audit recorded unexpected fields: %v", err)
	}
	guestTestRequest(t, ctx, left, http.MethodGet, "/v1/admin/accounts/"+player.ID, admin.AccessToken, nil, http.StatusOK, nil)
}

func TestPostgresOperatorAccountExportFencesRevokedSession(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	admin := roomTestSession(t, ctx, first, Admin, "operator")
	player := roomTestSession(t, ctx, first, Player, "game")
	started := make(chan struct{})
	finish := make(chan struct{})
	host := guestTestHost(t, second, func(options *APIOptions) {
		options.ExportGameData = func(ctx context.Context, _ *sql.Tx, _ string) (json.RawMessage, error) {
			close(started)
			select {
			case <-finish:
				return json.RawMessage(`{"owned":true}`), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	})
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/admin/accounts/"+player.ID+"/export",
		strings.NewReader(`{"reason":"Player requested a copy"}`))
	req.Header.Set("Authorization", "Bearer "+admin.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		host.Config.Handler.ServeHTTP(response, req)
		done <- response
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("the export never acquired its snapshot")
	}
	err := first.Logout(ctx, admin.Identity)
	close(finish)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case response := <-done:
		if response.Code != http.StatusUnauthorized || response.Header().Get("Content-Disposition") != "" {
			t.Fatalf("export was sent after the session was revoked: %d", response.Code)
		}
	case <-ctx.Done():
		t.Fatal("the export did not finish")
	}
	audit, err := first.auditHistory(ctx, auditFilter{Actor: admin.ID, Action: "export_player_account", Target: player.ID, Limit: 10})
	if err != nil || len(audit) != 0 {
		t.Fatalf("revoked export audit count: %d (%v)", len(audit), err)
	}
}
