package backend

import (
	"crypto/rand"
	"database/sql"
	"net/http"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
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
	receipt, err := recordOperatorChange(ctx, a.store, actor, "accounts.delete", r.Header.Get("Idempotency-Key"),
		deletePlayerAccountAction, account, body.Reason, nil, func(tx *sql.Tx) (string, error) {
			pair := orderedPair(actor.ID, account)
			var role Role
			for _, id := range []string{pair.first, pair.second} {
				if id == actor.ID {
					if err := lockAccounts(ctx, tx, id); err != nil {
						return "", err
					}
					continue
				}
				if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1 FOR UPDATE`, id).Scan(&role); err != nil {
					if IsMissing(err) {
						return "", ErrNotFound
					}
					return "", err
				}
			}
			if err := requireOperatorPermissions(ctx, tx, actor, "accounts.delete"); err != nil {
				return "", err
			}
			if err := lockAccessSession(ctx, tx, actor, access); err != nil {
				return "", err
			}
			if role != Player {
				return "", ErrForbidden
			}
			_, digest := credentials.NewToken()
			return a.deletions.ExpediteTx(ctx, tx, account, rand.Text(), digest)
		})
	if err != nil {
		return err
	}
	status, err := deletion.ByOperatorReceipt(ctx, a.store.db, receipt)
	if err != nil {
		return err
	}
	if status.State == "pending" {
		a.expediteRoomAccessCleanup(ctx, account)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusAccepted, struct {
		AccountDeletionStatus
		Receipt string `json:"receipt"`
	}{status, receipt})
	return nil
}

func (a *API) operatorAccountDeletion(w http.ResponseWriter, r *http.Request, actor Identity) error {
	account := r.PathValue("account")
	receipt := r.PathValue("receipt")
	if r.URL.RawQuery != "" || !ValidKey(account, 64) && !ValidKey(receipt, 32) {
		return ErrInvalid
	}
	ctx := r.Context()
	status, err := InTx(ctx, a.store, func(tx *sql.Tx) (AccountDeletionStatus, error) {
		if err := requireOperatorPermissions(ctx, tx, actor, "accounts.delete"); err != nil {
			return AccountDeletionStatus{}, err
		}
		if receipt != "" {
			return deletion.ByOperatorReceipt(ctx, tx, receipt)
		}
		return deletion.ByAccount(ctx, tx, account)
	})
	w.Header().Set("Cache-Control", "no-store")
	return Respond(w, status, err)
}
