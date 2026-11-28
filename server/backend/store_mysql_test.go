package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("ASTRA_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("use server/scripts/test_mysql.py for an isolated MySQL instance")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestMySQLCheckSchemaDetectsOldExplorationDrops(t *testing.T) {
	store := testStore(t)
	// A connection-local table shadows the fixture table without changing it.
	store.db.SetMaxOpenConns(1)
	if _, err := store.db.ExecContext(t.Context(), "CREATE TEMPORARY TABLE exploration_drops (id INT)"); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckSchema(t.Context()); err == nil || !strings.Contains(err.Error(), "exploration_drops.map_key") {
		t.Fatalf("no actionable schema error for an old v1 database: %v", err)
	}
}

func TestMySQLAccountsSessionsAndCharacterSave(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	email := strings.ToLower(rand.Text()) + "@example.test"
	password := rand.Text()
	account, err := store.CreateAccount(ctx, email, "海军先锋", password, Player)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateAccount(ctx, strings.ToUpper(email), "重复用户", password, Player); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate email: %v", err)
	}
	if _, err := store.Login(ctx, email, rand.Text()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("incorrect password: %v", err)
	}
	session, err := store.Login(ctx, strings.ToUpper(email), password)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := store.Authenticate(ctx, session.AccessToken)
	if err != nil || identity.ID != account.ID || identity.Role != Player || identity.SessionID != session.SessionID {
		t.Fatalf("invalid session identity: %v", err)
	}

	type refreshResult struct {
		session Session
		err     error
	}
	results := make(chan refreshResult, 2)
	for range 2 {
		go func() {
			refreshed, err := store.Refresh(ctx, session.RefreshToken)
			results <- refreshResult{refreshed, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || !errors.Is(second.err, ErrUnauthorized) || first.session.SessionID != session.SessionID {
		t.Fatalf("refresh token was not consumed exactly once: %v, %v", first.err, second.err)
	}
	if _, err := store.Authenticate(ctx, session.AccessToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("previous access token survived refresh: %v", err)
	}

	character, err := store.CreateCharacter(ctx, identity.ID, "玛琳", "arena", json.RawMessage(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Character(ctx, rand.Text(), character.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account could read the character: %v", err)
	}
	if err := store.SaveCharacter(ctx, identity.ID, character.ID, character.Revision, json.RawMessage(`{"level":2}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCharacter(ctx, identity.ID, character.ID, character.Revision, json.RawMessage(`{"level":3}`)); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save did not cause a version conflict: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = testStore(t)
	characters, err := store.Characters(ctx, identity.ID)
	if err != nil || len(characters) != 1 || characters[0].ID != character.ID || characters[0].Revision != 2 {
		t.Fatalf("character did not survive reconnecting to MySQL: %v", err)
	}
	var save struct {
		Level int `json:"level"`
	}
	if err := json.Unmarshal(characters[0].Save.Data, &save); err != nil || save.Level != 2 || characters[0].Save.FormatVersion != 1 {
		t.Fatalf("wrong durable save: %+v (%v)", save, err)
	}
	if err := store.Logout(ctx, first.session.Identity); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Authenticate(ctx, first.session.AccessToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked session was accepted: %v", err)
	}
}
