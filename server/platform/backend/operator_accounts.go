package backend

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/application/playeraccounts"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type AccountSummary struct {
	ID          string     `json:"id"`
	DisplayName string     `json:"display_name"`
	Role        Role       `json:"role"`
	Guest       bool       `json:"guest,omitempty"`
	BannedUntil *time.Time `json:"banned_until,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	Online      bool       `json:"online"`
}

type operatorAccountDirectory struct {
	Accounts   []AccountSummary `json:"accounts"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

type AccountDetails struct {
	AccountSummary
	EmailVerified   *bool  `json:"email_verified,omitempty"`
	Username        string `json:"username,omitempty"`
	ACLTemplate     string `json:"acl_template,omitempty"`
	ProfileRevision string `json:"profile_revision"`
}

type operatorAccountProfile struct {
	Account    AccountDetails `json:"account"`
	Characters *[]Character   `json:"characters,omitempty"`
}

const operatorAccountColumns = `a.id, a.display_name, a.role, a.guest, a.banned_until, a.created_at, ` + onlineSQL

func (a *API) registerOperatorAccountRoutes() {
	const path = "/v1/admin/accounts"
	a.operator("GET "+path, "accounts.read", a.listOperatorAccounts)
	if a.initializePlayer != nil {
		a.operator("POST "+path, playeraccounts.Permission, a.provisionOperatorPlayer)
	}
	a.operator("POST "+path+"/lookup", "accounts.read", a.lookupOperatorAccounts)
	a.operator("GET "+path+"/{account}", "accounts.read", a.operatorAccountDetail)
	a.operator("PATCH "+path+"/{account}/profile", accountProfileWritePermission, a.updateOperatorAccountDisplayName)
	a.operator("POST "+path+"/{account}/export", "accounts.export", a.exportOperatorAccount)
	a.operator("DELETE "+path+"/{account}", "accounts.delete", a.deleteOperatorAccount)
	a.operator("GET "+path+"/{account}/deletion", "accounts.delete", a.operatorAccountDeletion)
	a.operator("GET /v1/admin/account-deletions/{receipt}", "accounts.delete", a.operatorAccountDeletion)
	a.registerOperatorAccountImport(path)
	if !a.disableAccountSaveSlots {
		a.registerOperatorSaveSlotRoutes(path + "/{account}/save-slots")
	}
	a.registerOperatorAccountSecurityRoutes(path + "/{account}")
	a.operator("GET "+path+"/{account}/relations", "accounts.social.read", a.listOperatorAccountRelations)
	a.operator("DELETE "+path+"/{account}/relations/{other}", "accounts.social.write", a.removeOperatorAccountRelation)
}

func (a *API) listOperatorAccounts(w http.ResponseWriter, r *http.Request, actor Identity) error {
	query, limit, err := keysetPageQuery(r, "search")
	if err != nil {
		return err
	}
	search := strings.TrimSpace(query.Get("search"))
	if len(search) > 254 || !utf8.ValidString(search) || strings.ContainsRune(search, '\x00') {
		return ErrInvalid
	}
	ctx := r.Context()
	tx, err := a.store.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	access, err := operatorAccountAccess(ctx, tx, actor)
	if err != nil {
		return err
	}
	searchIdentity := slices.Contains(access.Permissions, "accounts.identity")
	scope := "accounts:" + actor.ID + ":" + strconv.FormatBool(searchIdentity) + ":" + search
	after, err := parseKeysetCursor(scope, query.Get("after"))
	if err != nil {
		return err
	}
	page, err := readOperatorAccountPage(ctx, tx, search, after, scope, searchIdentity, limit)
	if err != nil {
		return err
	}
	return Respond(w, page, tx.Commit())
}

func readOperatorAccountPage(ctx context.Context, tx *sql.Tx, search, after, scope string,
	searchIdentity bool, limit int) (operatorAccountDirectory, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+operatorAccountColumns+` FROM accounts a
		WHERE a.deletion_requested_at IS NULL AND a.id > $1 AND ($2::text = '' OR a.id = $2
			OR strpos(lower(a.display_name COLLATE "und-x-icu"), lower($2 COLLATE "und-x-icu")) > 0
			OR ($3 AND a.username = lower($2 COLLATE "C")))
		ORDER BY a.id LIMIT $4`, after, search, searchIdentity, limit+1)
	if err != nil {
		return operatorAccountDirectory{}, err
	}
	defer rows.Close()
	page := operatorAccountDirectory{Accounts: make([]AccountSummary, 0, limit)}
	for rows.Next() {
		if len(page.Accounts) == limit {
			page.NextCursor = keysetCursor(scope, page.Accounts[limit-1].ID)
			break
		}
		var item AccountSummary
		if err := rows.Scan(&item.ID, &item.DisplayName, &item.Role, &item.Guest, &item.BannedUntil, &item.CreatedAt, &item.Online); err != nil {
			return operatorAccountDirectory{}, err
		}
		page.Accounts = append(page.Accounts, item)
	}
	return page, rows.Err()
}

func (a *API) operatorAccountDetail(w http.ResponseWriter, r *http.Request, actor Identity) error {
	id := r.PathValue("account")
	if !ValidKey(id, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	ctx := r.Context()
	tx, err := a.store.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	access, err := operatorAccountAccess(ctx, tx, actor)
	if err != nil {
		return err
	}
	accounts, err := readAccountDetails(ctx, tx, []string{id}, slices.Contains(access.Permissions, "accounts.identity"),
		slices.Contains(access.Permissions, "acl.manage"))
	if err != nil {
		return err
	}
	if len(accounts) == 0 {
		return ErrNotFound
	}
	profile := operatorAccountProfile{Account: accounts[0]}
	if slices.Contains(access.Permissions, "characters.read") {
		characters, err := readCharacters(ctx, tx, id)
		if err != nil {
			return err
		}
		profile.Characters = &characters
	}
	return Respond(w, profile, tx.Commit())
}

func operatorAccountAccess(ctx context.Context, tx *sql.Tx, actor Identity) (staff.Access, error) {
	access, err := staff.ResolveAccess(ctx, tx, actor)
	if err == nil && !slices.Contains(access.Permissions, "accounts.read") {
		return staff.Access{}, ErrForbidden
	}
	return access, err
}

func (a *API) listOperatorAccountRelations(w http.ResponseWriter, r *http.Request, actor Identity) error {
	id := r.PathValue("account")
	if !ValidKey(id, 64) {
		return ErrInvalid
	}
	query, limit, err := keysetPageQuery(r, "state")
	if err != nil {
		return err
	}
	state := query.Get("state")
	ctx := r.Context()
	page, err := InTx(ctx, a.store, func(tx *sql.Tx) (SocialRelationPage, error) {
		if err := requireOperatorPermissions(ctx, tx, actor, "accounts.social.read"); err != nil {
			return SocialRelationPage{}, err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE id = $1)`, id).Scan(&exists); err != nil {
			return SocialRelationPage{}, err
		}
		if !exists {
			return SocialRelationPage{}, ErrNotFound
		}
		page, err := readSocialRelations(ctx, tx, id, state, query.Get("after"), limit, false)
		if err != nil {
			return SocialRelationPage{}, err
		}
		return page, writeCompletedAudit(ctx, tx, actor.ID, "inspect_account_relations", id, map[string]string{"state": state})
	})
	return Respond(w, page, err)
}

func (a *API) removeOperatorAccountRelation(w http.ResponseWriter, r *http.Request, actor Identity) error {
	id, other := r.PathValue("account"), r.PathValue("other")
	if !ValidKey(id, 64) || !ValidKey(other, 64) || id == other {
		return ErrInvalid
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &body); err != nil {
		return err
	}
	ctx := r.Context()
	accounts := []string{actor.ID, id, other}
	slices.Sort(accounts)
	_, err := recordOperatorChange(ctx, a.store, actor, "accounts.social.write", r.Header.Get("Idempotency-Key"),
		"remove_account_relation", id, body.Reason, map[string]string{"other_account_id": other}, func(tx *sql.Tx) (struct{}, error) {
			if err := lockAccounts(ctx, tx, slices.Compact(accounts)...); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, a.store.Social.RemoveFriendTx(ctx, tx, id, other)
		})
	return emptyResponse(w, err)
}
