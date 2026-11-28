package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/http"
	"strings"
)

const deletePlayerAccountAction = "delete_player_account"

func (a *API) deleteOperatorAccount(w http.ResponseWriter, r *http.Request, actor Identity) error {
	account := r.PathValue("account")
	if !ValidKey(account, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	if actor.ID == account {
		return ErrForbidden
	}
	var body struct {
		ConfirmAccountID string `json:"confirm_account_id"`
		Reason           string `json:"reason"`
	}
	if err := ReadJSON(w, r, &body); err != nil {
		return err
	}
	if body.ConfirmAccountID != account {
		return ErrInvalid
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	access, valid := tokenHash(token)
	if !valid {
		return ErrUnauthorized
	}
	ctx := r.Context()
	_, err := recordOperatorChange(ctx, a.store, actor, "accounts.delete", r.Header.Get("Idempotency-Key"),
		deletePlayerAccountAction, account, body.Reason, nil, func(tx *sql.Tx) (struct{}, error) {
			pair := orderedPair(actor.ID, account)
			if err := lockAccounts(ctx, tx, pair.first, pair.second); err != nil {
				return struct{}{}, err
			}
			if err := requireOperatorPermissions(ctx, tx, actor, "accounts.delete"); err != nil {
				return struct{}{}, err
			}
			var session string
			err := tx.QueryRowContext(ctx, `SELECT id FROM auth_sessions WHERE id = $1 AND account_id = $2
				AND scope = 'operator' AND access_hash = $3 AND revoked_at IS NULL AND access_expires > statement_timestamp()
				FOR UPDATE`, actor.SessionID, actor.ID, access[:]).Scan(&session)
			if IsMissing(err) {
				return struct{}{}, ErrUnauthorized
			}
			if err != nil {
				return struct{}{}, err
			}
			var role Role
			if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1 FOR UPDATE`, account).Scan(&role); err != nil {
				return struct{}{}, err
			}
			if role != Player {
				return struct{}{}, ErrForbidden
			}
			// Console users query by account ID. No player receipt is issued.
			var receipt [32]byte
			rand.Read(receipt[:])
			_, err = enqueueAccountDeletion(ctx, tx, account, receipt)
			return struct{}{}, err
		})
	if err != nil {
		return err
	}
	status, err := accountDeletionForAccount(ctx, a.store.db, account)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, status)
	return nil
}

func (a *API) operatorAccountDeletion(w http.ResponseWriter, r *http.Request, actor Identity) error {
	account := r.PathValue("account")
	if !ValidKey(account, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	ctx := r.Context()
	status, err := InTx(ctx, a.store, func(tx *sql.Tx) (accountDeletionStatus, error) {
		if err := requireOperatorPermissions(ctx, tx, actor, "accounts.delete"); err != nil {
			return accountDeletionStatus{}, err
		}
		return accountDeletionForAccount(ctx, tx, account)
	})
	return Respond(w, status, err)
}

func accountDeletionForAccount(ctx context.Context, db rowQuery, account string) (accountDeletionStatus, error) {
	return scanAccountDeletion(db.QueryRowContext(ctx, visibleAccountDeletion+` AND account_id = $1`, account))
}
