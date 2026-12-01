package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	boardshttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresTimeTrialStartsFromEmptyDatabase(t *testing.T) {
	dsn := os.Getenv("ASTRA_EXAMPLE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set ASTRA_EXAMPLE_TEST_POSTGRES_DSN to an empty, disposable database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db, err := openDatabase(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tables := func() []string {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT tablename FROM pg_catalog.pg_tables WHERE schemaname = current_schema()`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var found []string
		for rows.Next() {
			var table string
			if err := rows.Scan(&table); err != nil {
				t.Fatal(err)
			}
			found = append(found, table)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(found)
		return found
	}
	if found := tables(); len(found) != 0 {
		t.Fatalf("the example acceptance requires an empty database, found %v", found)
	}
	if err := schema.Install(ctx, db, scoreboards.SchemaV1()); err == nil || len(tables()) != 0 {
		t.Fatalf("install without account dependency must roll back: %v", err)
	}
	adminLogin := passwordAccount{Username: "operator", DisplayName: "Sprint operator", Password: rand.Text()}
	config, err := json.Marshal(settings{DatabaseDSN: dsn, Listen: "127.0.0.1:0", Operator: adminLogin})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "trial.local.json")
	if err := os.WriteFile(file, config, 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := run(ctx, []string{"init", "-config", file}, &output); err != nil {
		t.Fatal(err)
	}
	var board scoreboards.Board
	if err := json.NewDecoder(&output).Decode(&board); err != nil || board.Definition != raceBoard() {
		t.Fatalf("init returned an unexpected board: %+v (%v)", board, err)
	}
	output.Reset()
	if err := run(ctx, []string{"init", "-config", file}, &output); err != nil {
		t.Fatal(err)
	}
	var same scoreboards.Board
	if err := json.NewDecoder(&output).Decode(&same); err != nil || same != board {
		t.Fatalf("repeated init did not reuse the board: %+v (%v)", same, err)
	}
	wantTables := []string{"accounts", "audit_log", "auth_sessions", "operator_acl_templates", "operator_factors", "operator_mutation_receipts",
		"operator_password_resets", "platform_schema_components", "scoreboard_entries", "scoreboard_participants", "scoreboard_requests",
		"scoreboard_reset_listeners", "scoreboards"}
	if found := tables(); !slices.Equal(found, wantTables) {
		t.Fatalf("unexpected installed tables: %v", found)
	}

	serverContext, stopServer := context.WithCancel(ctx)
	serverOutput, outputWriter := io.Pipe()
	defer serverOutput.Close()
	serverDone := make(chan error, 1)
	go func() {
		err := run(serverContext, []string{"serve", "-config", file}, outputWriter)
		outputWriter.CloseWithError(err)
		serverDone <- err
	}()
	defer func() {
		stopServer()
		serverOutput.Close()
		if err := <-serverDone; err != nil {
			t.Errorf("example server shutdown: %v", err)
		}
	}()
	announcement, err := bufio.NewReader(serverOutput).ReadString('\n')
	address, ready := strings.CutPrefix(strings.TrimSpace(announcement), "Time trial listening at ")
	if err != nil || !ready {
		t.Fatalf("server startup: %q (%v)", announcement, err)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	request := func(method, route, token, key string, input any, want int, result any) {
		t.Helper()
		var body io.Reader
		if input != nil {
			encoded, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(encoded)
		}
		req, err := http.NewRequestWithContext(ctx, method, "http://"+address+route, body)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Idempotency-Key", key)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			data, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s %s returned %d, want %d (%s)", method, route, resp.StatusCode, want, data)
		}
		if result != nil {
			if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
				t.Fatal(err)
			}
		}
	}
	register := func(username, name string) identity.Session {
		t.Helper()
		password := rand.Text()
		var account identity.Account
		request("POST", "/v1/accounts", "", "", passwordAccount{Username: username, DisplayName: name, Password: password}, 201, &account)
		var session identity.Session
		request("POST", "/v1/sessions", "", "", loginInput{Username: username, Password: password}, 201, &session)
		if session.ID != account.ID || session.Scope != "game" || session.AccessToken == "" {
			t.Fatalf("unexpected login for account %s", account.ID)
		}
		return session
	}
	a := register("runner-a", "Runner A")
	b := register("runner-b", "Runner B")
	refresh := map[string]string{"refresh_token": b.RefreshToken}
	var renewed identity.Session
	request("POST", "/v1/sessions/refresh", "", "", refresh, 200, &renewed)
	if renewed.ID != b.ID || renewed.SessionID != b.SessionID || renewed.AccessToken == b.AccessToken {
		t.Fatal("refresh must rotate credentials for the same session")
	}
	request("POST", "/v1/sessions/refresh", "", "", refresh, 401, nil)
	request("GET", "/v1/scoreboards", b.AccessToken, "", nil, 401, nil)
	b = renewed
	var admin identity.Session
	request("POST", "/v1/admin/sessions", "", "", loginInput{Username: adminLogin.Username, Password: adminLogin.Password}, 201, &admin)
	if _, err := db.ExecContext(ctx, `UPDATE accounts SET operator_mfa_required = TRUE WHERE id = $1`, admin.ID); err != nil {
		t.Fatal(err)
	}
	request("POST", "/v1/admin/sessions", "", "", loginInput{Username: adminLogin.Username, Password: adminLogin.Password}, 403, nil)
	request("GET", "/v1/rooms", a.AccessToken, "", nil, 404, nil)
	request("GET", "/v1/characters", a.AccessToken, "", nil, 404, nil)
	request("GET", "/v1/admin/scoreboards", a.AccessToken, "", nil, 403, nil)
	request("POST", "/v1/scoreboards/sprint", a.AccessToken, "", map[string]int{"milliseconds": 1}, 405, nil)

	output.Reset()
	args := []string{"record", "-config", file, "-board", board.ID, "-account", a.ID, "-request", "attempt-a", "-milliseconds", "7850"}
	if err := run(ctx, args, &output); err != nil {
		t.Fatal(err)
	}
	var result scoreboards.Submission
	if err := json.NewDecoder(&output).Decode(&result); err != nil || result.ParticipantID != a.ID || result.Score != 7850 {
		t.Fatalf("trusted record: %+v (%v)", result, err)
	}
	boards := scoreboards.New(db)
	if worse, err := recordResult(ctx, boards, resultInput{board.ID, a.ID, "attempt-slower", 8300}); err != nil || worse.Applied || worse.Score != 7850 {
		t.Fatalf("slower time replaced the best: %+v (%v)", worse, err)
	}
	if _, err := recordResult(ctx, boards, resultInput{board.ID, b.ID, "attempt-b", 8000}); err != nil {
		t.Fatal(err)
	}
	if _, err := recordResult(ctx, boards, resultInput{board.ID, admin.ID, "unregistered", 1}); !errors.Is(err, scoreboards.ErrNotFound) {
		t.Fatalf("unregistered account was scored: %v", err)
	}
	const ranking = "/v1/scoreboards/sprint"
	var page scoreboards.Page
	request("GET", ranking, a.AccessToken, "", nil, 200, &page)
	if len(page.Entries) != 2 || page.Entries[0].ParticipantID != a.ID || page.Entries[0].Rank != 1 || page.Entries[1].ParticipantID != b.ID {
		t.Fatalf("account standings did not use the race rule: %+v", page.Entries)
	}
	if _, err := db.ExecContext(ctx, `UPDATE accounts SET display_name = 'Renamed runner' WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	request("POST", ranking+"/lookup", b.AccessToken, "", map[string][]string{"participant_ids": {a.ID}}, 200, &page)
	if len(page.Entries) != 1 || page.Entries[0].Name != "Renamed runner" {
		t.Fatalf("the account name was not reflected in its entry: %+v", page.Entries)
	}
	var operatorPage boardshttp.OperatorPage
	request("GET", "/v1/admin/scoreboards/sprint?participant_id="+a.ID, admin.AccessToken, "", nil, 200, &operatorPage)
	if len(operatorPage.Entries) != 1 || operatorPage.Entries[0].ParticipantID != a.ID {
		t.Fatalf("operator participant filter: %+v", operatorPage.Entries)
	}
	edit := map[string]any{"window_id": 0, "revision": operatorPage.Entries[0].Revision, "score": 9000, "secondary_score": 0, "reason": "Correct timing"}
	path := "/v1/admin/scoreboards/" + board.ID + "/entries/" + a.ID
	for range 2 {
		request("PUT", path, admin.AccessToken, "correct-sprint", edit, 204, nil)
	}
	var auditCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE actor_id = $1 AND target = $2
		AND action = 'correct_scoreboard_entry' AND details->'change'->>'participant_id' = $3 AND outcome = 'success'`,
		admin.ID, board.ID, a.ID).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("audited correction did not commit once: %d (%v)", auditCount, err)
	}
	request("GET", ranking, b.AccessToken, "", nil, 200, &page)
	if len(page.Entries) != 2 || page.Entries[0].ParticipantID != b.ID {
		t.Fatalf("corrected time did not rerank the runners: %+v", page.Entries)
	}
	deleteTrialAccount(t, ctx, db, a.ID)
	request("GET", ranking, b.AccessToken, "", nil, 200, &page)
	if len(page.Entries) != 1 || page.Entries[0].ParticipantID != b.ID {
		t.Fatalf("deleted participant still ranked: %+v", page.Entries)
	}
	var anonymized bool
	if err := db.QueryRowContext(ctx, `SELECT participant_id IS NULL AND response_data IS NULL FROM scoreboard_requests
		WHERE board_id = $1 AND request_key = 'attempt-a'`, board.ID).Scan(&anonymized); err != nil || !anonymized {
		t.Fatalf("participant removal did not clear the response: %t (%v)", anonymized, err)
	}
	if _, err := recordResult(ctx, boards, resultInput{board.ID, b.ID, "attempt-a", 7850}); !errors.Is(err, scoreboards.ErrConflict) {
		t.Fatalf("participant removal released the original request key: %v", err)
	}
	request("DELETE", "/v1/sessions/current", b.AccessToken, "", nil, 204, nil)
	request("GET", ranking, b.AccessToken, "", nil, 401, nil)
}

func deleteTrialAccount(t *testing.T, ctx context.Context, db *sql.DB, id string) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions WHERE account_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM accounts WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
