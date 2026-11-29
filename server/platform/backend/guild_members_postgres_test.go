package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func TestPostgresGuildRosterAndBulkChangesAcrossHosts(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 16*time.Second)
	defer stop()
	entry, worker := chatPresenceFixtureHosts(t, ctx, entryStore, workerStore)
	owner := roomTestSession(t, ctx, entryStore, Player, "game")
	alice := roomTestSession(t, ctx, workerStore, Player, "game")
	bob := roomTestSession(t, ctx, workerStore, Player, "game")
	selfLeaving := roomTestSession(t, ctx, workerStore, Player, "game")
	outsider := roomTestSession(t, ctx, workerStore, Player, "game")
	staff := roomTestSession(t, ctx, workerStore, Admin, "operator")
	guild, err := entryStore.Guilds.Create(ctx, owner.ID, "Roster "+rand.Text()[:18], true)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []Session{alice, bob, selfLeaving} {
		if _, err := workerStore.Guilds.Join(ctx, guild.ID, member.ID); err != nil {
			t.Fatal(err)
		}
	}
	path := "/v1/guilds/" + guild.ID + "/members"
	read := func(actor Session, query string, status int) guilds.MemberPage {
		t.Helper()
		var page guilds.MemberPage
		roomTestRequest(t, ctx, worker, http.MethodGet, path+query, actor.AccessToken, "", status, &page)
		return page
	}
	change := func(actor Session, action string, status int, accounts ...string) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"action": action, "account_ids": accounts})
		if err != nil {
			t.Fatal(err)
		}
		roomTestRequest(t, ctx, entry, http.MethodPost, path+"/batch", actor.AccessToken, string(raw), status, nil)
	}
	adminPath := "/v1/admin/guilds/" + guild.ID + "/members"
	read(outsider, "", http.StatusForbidden)
	roomTestRequest(t, ctx, worker, http.MethodGet, adminPath, outsider.AccessToken, "", http.StatusForbidden, nil)
	read(owner, "?role=participant", http.StatusBadRequest)
	if got := read(alice, "?role=owner", http.StatusOK); len(got.Members) != 1 || got.Members[0].Account != owner.ID ||
		got.Members[0].Role != "owner" || got.NextCursor != "" {
		t.Fatalf("current member's owner query returned %+v", got)
	}
	initial := read(alice, "?role=member&limit=1", http.StatusOK)
	expected := []string{alice.ID, bob.ID, selfLeaving.ID}
	slices.Sort(expected)
	if len(initial.Members) != 1 || initial.Members[0].Account != expected[0] || initial.NextCursor == "" {
		t.Fatalf("first member page returned %+v", initial)
	}
	cursor := url.QueryEscape(initial.NextCursor)
	read(alice, "?role=owner&after="+cursor, http.StatusBadRequest)
	read(alice, "?after="+cursor, http.StatusBadRequest)
	last := read(alice, "?role=member&after="+cursor, http.StatusOK)
	if len(last.Members) != 2 || last.Members[0].Account != expected[1] ||
		last.Members[1].Account != expected[2] || last.NextCursor != "" {
		t.Fatalf("filtered cursor did not continue in roster order: %+v", last)
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, adminPath+"?role=member&after="+cursor,
		staff.AccessToken, "", http.StatusBadRequest, nil)
	change(alice, "kick", http.StatusForbidden, alice.ID)
	change(alice, "promote", http.StatusForbidden, bob.ID)
	change(owner, "demote", http.StatusForbidden, alice.ID, owner.ID)
	change(owner, "promote", http.StatusForbidden, alice.ID, outsider.ID)
	change(owner, "promote", http.StatusBadRequest)
	change(owner, "unknown", http.StatusBadRequest, alice.ID)
	before := guildRosterRevision(t, ctx, workerStore, guild.ID)
	change(owner, "promote", http.StatusNoContent, alice.ID, bob.ID, alice.ID)
	if after := guildRosterRevision(t, ctx, workerStore, guild.ID); after != before+1 {
		t.Fatalf("batch promoted with revision %d, wanted %d", after, before+1)
	}
	got := read(owner, "?role=officer", http.StatusOK)
	if len(got.Members) != 2 || !slices.ContainsFunc(got.Members, func(m guilds.Member) bool { return m.Account == alice.ID }) ||
		!slices.ContainsFunc(got.Members, func(m guilds.Member) bool { return m.Account == bob.ID }) {
		t.Fatalf("officer page did not reflect a whole batch: %+v", got)
	}
	var adminPage guilds.OperatorRoster
	roomTestRequest(t, ctx, worker, http.MethodGet, adminPath+"?role=officer&limit=1",
		staff.AccessToken, "", http.StatusOK, &adminPage)
	if adminPage.Guild.Size != 4 || len(adminPage.Members) != 1 || adminPage.Members[0].Role != "officer" ||
		adminPage.Members[0].JoinedAt.IsZero() || adminPage.NextCursor == "" {
		t.Fatalf("operator filtered roster invalid: %+v", adminPage)
	}
	roomTestRequest(t, ctx, worker, http.MethodGet,
		adminPath+"?role=member&after="+url.QueryEscape(adminPage.NextCursor), staff.AccessToken, "", http.StatusBadRequest, nil)
	change(alice, "kick", http.StatusForbidden, selfLeaving.ID)
	change(owner, "demote", http.StatusNoContent, bob.ID, alice.ID)
	if got := read(owner, "?role=officer", http.StatusOK); got.Members == nil || len(got.Members) != 0 {
		t.Fatalf("demoted officers remained in filtered roster: %+v", got)
	}
	roomTestRequest(t, ctx, worker, http.MethodDelete, path+"/"+selfLeaving.ID, selfLeaving.AccessToken, "", http.StatusNoContent, nil)
	read(selfLeaving, "", http.StatusForbidden)

	chat, _ := openChatPresenceFixture(t, ctx, worker, chatPresenceFixturePath("guild", guild.ID), alice)
	change(owner, "kick", http.StatusNoContent, alice.ID, bob.ID)
	assertChatPresenceFixtureRevoked(t, chat.reader)
	read(alice, "", http.StatusForbidden)
	read(bob, "", http.StatusForbidden)
	current := read(owner, "", http.StatusOK)
	if len(current.Members) != 1 || current.Members[0].Account != owner.ID {
		t.Fatalf("kick left an unexpected roster: %+v", current)
	}
	// Kicking keeps the open-guild join policy available.
	if _, err := workerStore.Guilds.Join(ctx, guild.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresGuildBulkChangesRollbackAndRecheckOwner(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	owner := roomTestSession(t, ctx, first, Player, "game")
	successor := roomTestSession(t, ctx, first, Player, "game")
	one := roomTestSession(t, ctx, second, Player, "game")
	two := roomTestSession(t, ctx, second, Player, "game")
	guild, err := first.Guilds.Create(ctx, owner.ID, "Fencing "+rand.Text()[:18], true)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []Session{successor, one, two} {
		if _, err := second.Guilds.Join(ctx, guild.ID, member.ID); err != nil {
			t.Fatal(err)
		}
	}
	targets := []string{one.ID, two.ID}
	slices.Sort(targets)
	before := guildRosterRevision(t, ctx, second, guild.ID)
	constraint := "test_guild_batch_" + strings.ToLower(rand.Text())
	exec := func(query string) {
		t.Helper()
		if _, err := first.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(fmt.Sprintf("ALTER TABLE guild_members ADD CONSTRAINT %s CHECK (account_id <> '%s' OR member_role <> 'officer') NOT VALID",
		constraint, targets[1]))
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = first.db.ExecContext(cleanup, "ALTER TABLE guild_members DROP CONSTRAINT IF EXISTS "+constraint)
	})
	if err := first.Guilds.ChangeMembers(ctx, guild.ID, owner.ID, targets, guilds.Promote); SQLState(err) != "23514" {
		t.Fatalf("expected a target constraint to fail the whole batch: %v", err)
	}
	for _, target := range targets {
		if role, err := guilds.Role(ctx, second.db, guild.ID, target); err != nil || role != "member" {
			t.Fatalf("failing target partially promoted a sibling: %s %v", role, err)
		}
	}
	if after := guildRosterRevision(t, ctx, second, guild.ID); after != before {
		t.Fatalf("failed batch advanced the revision: %d -> %d", before, after)
	}
	exec("ALTER TABLE guild_members DROP CONSTRAINT " + constraint)

	transfer, err := second.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer transfer.Rollback()
	accounts := []string{owner.ID, successor.ID}
	slices.Sort(accounts)
	if err := lockAccounts(ctx, transfer, accounts...); err != nil {
		t.Fatal(err)
	}
	if _, err := guilds.LockTx(ctx, transfer, guild.ID); err != nil {
		t.Fatal(err)
	}
	if err := first.Guilds.TransferTx(ctx, transfer, guild.ID, owner.ID, successor.ID); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- first.Guilds.ChangeMembers(ctx, guild.ID, owner.ID, targets, guilds.Kick) }()
	analyticsEventually(t, ctx, func() bool {
		var waiting bool
		err := first.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND state = 'active'
			AND query = 'SELECT open_join FROM guilds WHERE id = $1 FOR UPDATE')`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if err := transfer.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, guilds.ErrForbidden) {
		t.Fatalf("a former owner applied a queued command: %v", err)
	}
	if got := guildRosterRevision(t, ctx, first, guild.ID); got != before+1 {
		t.Fatalf("unauthorized batch or transfer recorded wrong revision %d", got)
	}
	if err := second.Guilds.ChangeMembers(ctx, guild.ID, successor.ID, targets, guilds.Promote); err != nil {
		t.Fatalf("current owner could not promote remaining targets: %v", err)
	}
}

func TestPostgresGuildRosterSDK(t *testing.T) {
	dll := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" {
		t.Skip("run the database fixture with --client to exercise the C# guild SDK")
	}
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 16*time.Second)
	defer stop()
	entry, worker := operatorTestHost(t, first, nil), operatorTestHost(t, second, nil)
	cmd := exec.CommandContext(ctx, "dotnet", dll, "guild-members", entry.URL, worker.URL)
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "GUILD_MEMBERS_OK") {
		t.Fatalf("C# guild roster integration failed: %v\n%s", err, output)
	}
}

func guildRosterRevision(t *testing.T, ctx context.Context, store *Store, guild string) int64 {
	t.Helper()
	var revision int64
	if err := store.db.QueryRowContext(ctx, `SELECT revision FROM guilds WHERE id = $1`, guild).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return revision
}
