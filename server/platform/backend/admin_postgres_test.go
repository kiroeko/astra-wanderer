package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresOperatorAccountSearchPermissionsAndAudit(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	create := func(displayName string, role Role) Account {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: displayName, Password: rand.Text()}, role)
		if err != nil {
			t.Fatal(err)
		}
		return account
	}
	admin := Identity{Account: create("Audit", Admin), Scope: "operator"}
	key := rand.Text()[:8]
	player := create("TeamÄö%_"+key, Player)
	create("TeamÄöAb"+key, Player)
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	matches, err := readOperatorAccountPage(ctx, tx, "äÖ%_"+key, "", "test", false, 32)
	if err != nil || len(matches.Accounts) != 1 || matches.Accounts[0].ID != player.ID {
		t.Fatalf("literal account substring: %v %v", matches, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	const action = "test_account_role"
	for _, role := range []Role{Operator, Admin} {
		err := store.audit(ctx, admin, action, player.ID, map[string]Role{"role": role}, func() error {
			return store.changeRole(ctx, admin, player.ID, role)
		})
		if role == Operator && err != nil || role == Admin && !errors.Is(err, ErrInvalid) {
			t.Fatalf("audit wrapped wrong result: role %s, err %v", role, err)
		}
	}
	events, err := store.auditHistory(ctx, auditFilter{Actor: admin.ID, Target: player.ID, Action: action, Before: math.MaxUint64, Limit: 2})
	if err != nil || len(events) != 2 || events[0].Outcome != "failed" || events[1].Outcome != "success" ||
		events[0].ID <= events[1].ID || string(events[0].Details) == "" {
		t.Fatalf("wrong filtered outcomes or ordering: %+v %v", events, err)
	}
	page, err := store.auditHistory(ctx, auditFilter{Actor: admin.ID, Action: action, Target: player.ID, Before: events[0].ID,
		From: events[1].CreatedAt, Until: events[0].CreatedAt.Add(time.Second), Limit: 1})
	if err != nil || len(page) != 1 || page[0].ID != events[1].ID {
		t.Fatalf("audit bounds and descending cursor: %+v %v", page, err)
	}
	if err := store.banAccount(ctx, Identity{Account: player, Scope: "operator"}, admin.ID, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a stale lower-privilege identity managed an admin: %v", err)
	}
}

// Exercise the unique-index conflict wait, including PostgreSQL's fresh statement
// snapshot after another transaction has redeemed and removed the invitation.
func TestPostgresOperatorReissueWhileInvitationIsClaimed(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	admin, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Issuer", Password: rand.Text()}, Admin)
	if err != nil {
		t.Fatal(err)
	}
	actor := Identity{Account: admin, Scope: "operator"}
	input := staff.InvitationInput{Username: strings.ToLower(rand.Text()), Email: strings.ToLower(rand.Text()) + "@example.test", DisplayName: "Ops", Role: Operator}
	if _, err := store.inviteOperator(ctx, actor, input); err != nil {
		t.Fatal(err)
	}
	credential, err := store.passwords.Record(ctx, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var locker int
	if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM operator_invitations WHERE username=$1 FOR UPDATE`, input.Username).Scan(&locker); err != nil {
		t.Fatal(err)
	}
	reissued := make(chan error, 1)
	go func() {
		_, err := store.inviteOperator(ctx, actor, input)
		reissued <- err
	}()
	for {
		var blocked bool
		if err := store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, locker).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-reissued:
			t.Fatalf("reissue skipped the outstanding claim lock: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	claimed := Account{ID: rand.Text(), Username: input.Username, Email: input.Email, DisplayName: input.DisplayName, Role: input.Role}
	if err := identity.InsertAccount(ctx, tx, claimed, credential, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM operator_invitations WHERE username=$1`, input.Username); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-reissued; !errors.Is(err, staff.ErrConflict) {
		t.Fatalf("reissue after claim: %v", err)
	}
	input.Template = "missing-template"
	if _, err := store.inviteOperator(ctx, actor, input); !errors.Is(err, staff.ErrConflict) {
		t.Fatalf("an existing recipient must take precedence over an unknown template: %v", err)
	}

	var pending bool
	if err := store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM operator_invitations WHERE username=$1)`, input.Username).Scan(&pending); err != nil || pending {
		t.Fatalf("an already claimed account has a pending invitation: pending=%v err=%v", pending, err)
	}
}
