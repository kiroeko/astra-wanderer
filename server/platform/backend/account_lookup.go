package backend

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
)

const maxAccountLookup = 64

// LookupAccounts is a trusted service read, including private profile fields.
// Results omit missing or deleting accounts and retain first-requested order.
func (s *Store) LookupAccounts(ctx context.Context, ids []string) ([]AccountDetails, error) {
	if err := validateAccountLookup(ids); err != nil {
		return nil, err
	}
	return readAccountDetails(ctx, s.db, ids, true, false)
}

func validateAccountLookup(ids []string) error {
	if len(ids) > maxAccountLookup {
		return ErrInvalid
	}
	for _, id := range ids {
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
	}
	return nil
}

func readAccountDetails(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, ids []string, identity, acl bool) ([]AccountDetails, error) {
	accounts := make([]AccountDetails, 0, len(ids))
	if len(ids) == 0 {
		return accounts, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT `+operatorAccountColumns+`,
		CASE WHEN $2 THEN a.email ELSE '' END, CASE WHEN $2 THEN a.username ELSE '' END,
		CASE WHEN $2 AND a.email <> '' THEN EXISTS (SELECT 1 FROM account_email_verifications v
			WHERE v.account_id = a.id AND v.email = a.email AND v.verified_at IS NOT NULL) END,
		CASE WHEN $3 THEN COALESCE(a.operator_acl_key, '') ELSE '' END, a.profile_revision::text
		FROM (SELECT id, min(position) AS position FROM unnest($1::varchar[])
			WITH ORDINALITY AS requested(id, position) GROUP BY id) wanted
		JOIN accounts a ON a.id = wanted.id
		WHERE a.deletion_requested_at IS NULL ORDER BY wanted.position`, ids, identity, acl)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item AccountDetails
		if err := rows.Scan(&item.ID, &item.DisplayName, &item.Role, &item.Guest, &item.BannedUntil, &item.CreatedAt, &item.Online,
			&item.Email, &item.Username, &item.EmailVerified, &item.ACLTemplate, &item.ProfileRevision); err != nil {
			return nil, err
		}
		accounts = append(accounts, item)
	}
	return accounts, rows.Err()
}

func (a *API) lookupOperatorAccounts(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		AccountIDs []string `json:"account_ids"`
	}
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if err := validateAccountLookup(input.AccountIDs); err != nil {
		return err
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
	accounts, err := readAccountDetails(ctx, tx, input.AccountIDs, slices.Contains(access.Permissions, "accounts.identity"),
		slices.Contains(access.Permissions, "acl.manage"))
	if err != nil {
		return err
	}
	return Respond(w, struct {
		Accounts []AccountDetails `json:"accounts"`
	}{accounts}, tx.Commit())
}
