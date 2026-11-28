package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPostgresOperatorAccountImportIsolatesOtherStorageOwners(t *testing.T) {
	left, right := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	admin := roomTestSession(t, ctx, left, Admin, "operator")
	target := roomTestSession(t, ctx, left, Player, "game")
	peer := roomTestSession(t, ctx, right, Player, "game")
	collection := StorageCollection{Key: strings.ToLower(rand.Text()), ClientWritable: true}
	original, err := left.PutStorageObject(ctx, collection, target.ID, "original", "", json.RawMessage(`{"before":true}`))
	if err != nil {
		t.Fatal(err)
	}
	applying, finish := make(chan struct{}), make(chan struct{})
	host := guestTestHost(t, left, func(options *APIOptions) {
		options.Collections = []StorageCollection{collection}
		options.ImportGameData = func(json.RawMessage, []string) (AccountImportGamePlan, error) {
			return AccountImportGamePlan{Apply: func(ctx context.Context, _ *sql.Tx, _ string, _ map[string]string) error {
				close(applying)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-finish:
					return ErrConflict
				}
			}}, nil
		}
	})
	archive, err := json.Marshal(AccountExport{
		FormatVersion: 1, Account: AccountExportProfile{ID: rand.Text(), DisplayName: "Source", Role: Player},
		Characters: []json.RawMessage{}, StorageObjects: []json.RawMessage{}, SaveSlots: []json.RawMessage{},
		Wallets: []json.RawMessage{}, Items: []json.RawMessage{}, GameData: json.RawMessage(`{"late":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(operatorAccountImportInput{
		Archive: archive, ConfirmAccountID: target.ID, Reason: "Restore previous data",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/admin/accounts/"+target.ID+"/import", bytes.NewReader(input))
	req.Header.Set("Authorization", "Bearer "+admin.AccessToken)
	req.Header.Set("Idempotency-Key", rand.Text())
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		host.Config.Handler.ServeHTTP(recorder, req)
		response <- recorder
	}()
	select {
	case <-applying:
	case recorder := <-response:
		t.Fatalf("import exited before applying the game section: %d %s", recorder.Code, recorder.Body)
	case <-ctx.Done():
		t.Fatal("import never reached the game section")
	}
	writeCtx, stopWrite := context.WithTimeout(ctx, time.Second)
	_, writeErr := right.PutStorageObject(writeCtx, collection, peer.ID, "unrelated", "", json.RawMessage(`{"ready":true}`))
	stopWrite()
	close(finish)
	if writeErr != nil {
		t.Fatalf("restoration blocked another owner writing into the same collection: %v", writeErr)
	}
	select {
	case recorder := <-response:
		if recorder.Code != http.StatusConflict {
			t.Fatalf("late game conflict returned %d: %s", recorder.Code, recorder.Body)
		}
	case <-ctx.Done():
		t.Fatal("failed import did not roll back")
	}
	current, err := right.storageObject(ctx, collection.Key, target.ID, "original", target.ID)
	if err != nil || current.Revision != original.Revision || !bytes.Equal(current.Value, original.Value) {
		t.Fatalf("late conflict failed to restore the original storage row: %v", err)
	}
	var count int
	if err := right.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE target = $1 AND action = 'restore_player_account'`, target.ID).
		Scan(&count); err != nil || count != 0 {
		t.Fatalf("a rolled back import left an audit: %d (%v)", count, err)
	}
}
