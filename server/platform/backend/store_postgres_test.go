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

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func testPostgresStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("ASTRA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set ASTRA_TEST_POSTGRES_DSN to run against a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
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

func TestPostgresAccountsSessionsAndCharacterSave(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	username := strings.ToLower(rand.Text())
	password := rand.Text()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "海军先锋", Password: password}, Player)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToUpper(username), DisplayName: "重复用户", Password: password}, Player); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate username: %v", err)
	}
	if _, err := store.Login(ctx, username, rand.Text()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("incorrect password: %v", err)
	}
	session, err := store.Login(ctx, strings.ToUpper(username), password)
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
	store = testPostgresStore(t)
	characters, err := store.Characters(ctx, identity.ID)
	if err != nil || len(characters) != 1 || characters[0].ID != character.ID || characters[0].Revision != 2 {
		t.Fatalf("character did not survive reconnecting to PostgreSQL: %v", err)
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

func TestPostgresPlatformLoginAndPasswordRecovery(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	password, replacement := rand.Text(), rand.Text()
	admin, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Provisioned", Password: password, Email: rand.Text() + "@example.test"}, Admin)
	if err != nil || admin.Role != Admin {
		t.Fatalf("provision admin: %v, %v", admin.Role, err)
	}
	original, err := store.Login(ctx, admin.Username, password)
	if err != nil || original.Role != Admin || original.Scope != "game" ||
		original.RefreshExpires.Sub(original.AccessExpires) != identity.RefreshLifetime-identity.AccessLifetime {
		t.Fatalf("game session for provisioned admin: role=%s scope=%s, %v", original.Role, original.Scope, err)
	}
	other, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Other", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	provider, external := "test-platform", rand.Text()
	for range 2 {
		if err := store.linkPlatform(ctx, admin.ID, provider, external); err != nil {
			t.Fatalf("platform link retry: %v", err)
		}
	}
	if err := store.linkPlatform(ctx, other.ID, provider, external); !errors.Is(err, ErrConflict) {
		t.Fatalf("same external identity bound to another account: %v", err)
	}
	platform, err := store.platformLogin(ctx, provider, external)
	if err != nil || platform.ID != admin.ID {
		t.Fatalf("platform login for original owner: %v", err)
	}
	if err := store.unlinkPlatform(ctx, admin.ID, provider); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Refresh(ctx, platform.RefreshToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unlinked identity could refresh: %v", err)
	}
	if _, err := store.platformLogin(ctx, provider, external); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unlinked identity could log in: %v", err)
	}
	if _, err := store.Authenticate(ctx, original.AccessToken); err != nil {
		t.Fatalf("unlink also revoked unrelated password session: %v", err)
	}
	verifyRecoveryEmail(t, ctx, store, original)
	mail, err := identity.StartPasswordReset(ctx, store.db, admin.Username)
	if err != nil || mail.Code == "" {
		t.Fatalf("start password reset: %v", err)
	}
	if again, err := identity.StartPasswordReset(ctx, store.db, admin.Username); err != nil || again.Code != "" {
		t.Fatalf("resend within the cooldown yielded a code: %v", err)
	}
	resetResults := make(chan error, 2)
	for range 2 {
		go func() { resetResults <- identity.ResetPassword(ctx, store.db, store.passwords, mail.Code, replacement) }()
	}
	first, second := <-resetResults, <-resetResults
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, identity.ErrInvalidResetCode) {
		t.Fatalf("reset race: %v, %v", first, second)
	}
	if _, err := store.Authenticate(ctx, original.AccessToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("password reset left previous access token usable: %v", err)
	}
	if _, err := store.Login(ctx, admin.Username, password); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("old password remained usable: %v", err)
	}
	if _, err := store.Login(ctx, admin.Username, replacement); err != nil {
		t.Fatalf("replacement password: %v", err)
	}
}

func TestPostgresConcurrentCharacterLimitAndSave(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Limit", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan error, maxCharactersPerAccount+2)
	create := func() {
		_, err := store.CreateCharacter(ctx, account.ID, rand.Text(), "vanguard", json.RawMessage(`{"level":1}`))
		out <- err
	}
	for range cap(out) {
		go create()
	}
	conflicts := 0
	for range cap(out) {
		switch err := <-out; {
		case errors.Is(err, ErrConflict):
			conflicts++
		case err != nil:
			t.Fatal(err)
		}
	}
	chars, err := store.Characters(ctx, account.ID)
	if err != nil || len(chars) != maxCharactersPerAccount || conflicts != 2 {
		t.Fatalf("concurrent character cap: characters=%d conflicts=%d err=%v", len(chars), conflicts, err)
	}
	character := chars[0]
	for _, value := range []string{`{"score":9007199254740993}`, `{"score":9007199254740995}`} {
		go func() {
			out <- store.SaveCharacter(ctx, account.ID, character.ID, character.Revision, json.RawMessage(value))
		}()
	}
	first, second := <-out, <-out
	if first != nil {
		first, second = second, first
	}
	saved, err := store.Character(ctx, account.ID, character.ID)
	var data struct{ Score uint64 }
	if err != nil || first != nil || !errors.Is(second, ErrConflict) || saved.Revision != character.Revision+1 ||
		json.Unmarshal(saved.Save.Data, &data) != nil || data.Score != 9007199254740993 && data.Score != 9007199254740995 {
		t.Fatalf("one complete save must win: revision=%d score=%d err=%v/%v/%v", saved.Revision, data.Score, err, first, second)
	}
	// The v1 revision is unsigned even when its high bit is set.
	const highRevision = uint64(1)<<63 + 17
	if _, err := store.db.ExecContext(ctx, `UPDATE characters SET save_version = 9223372036854775825 WHERE id = $1`, character.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCharacter(ctx, account.ID, character.ID, highRevision, json.RawMessage(`{}`)); err != nil {
		t.Fatalf("save with unsigned revision: %v", err)
	}
	high, err := store.Character(ctx, account.ID, character.ID)
	if err != nil || high.Revision != highRevision+1 {
		t.Fatalf("unsigned revision round trip: %d, %v", high.Revision, err)
	}

}
