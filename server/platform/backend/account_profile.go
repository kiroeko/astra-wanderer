package backend

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"
)

const accountProfileWritePermission = "accounts.profile.write"

type accountDisplayNameInput struct {
	DisplayName string `json:"display_name"`
	Revision    string `json:"revision"`
}

func (input *accountDisplayNameInput) normalize() error {
	input.DisplayName = strings.TrimSpace(input.DisplayName)
	revision, err := strconv.ParseInt(input.Revision, 10, 64)
	if err != nil || revision < 1 || input.Revision != strconv.FormatInt(revision, 10) || !validName(input.DisplayName) {
		return ErrInvalid
	}
	return nil
}

type accountDisplayNameResult struct {
	AccountID       string `json:"account_id"`
	DisplayName     string `json:"display_name"`
	ProfileRevision string `json:"profile_revision"`
}

// All editable display names go through this write. The caller has already
// locked the account, and an unchanged byte-for-byte name needs no revision.
func writeAccountDisplayName(ctx context.Context, tx *sql.Tx, account, name string) (string, error) {
	var revision string
	err := tx.QueryRowContext(ctx, `UPDATE accounts SET display_name = $2, profile_revision = profile_revision + 1
		WHERE id = $1 AND display_name COLLATE "C" IS DISTINCT FROM $2 RETURNING profile_revision::text`, account, name).
		Scan(&revision)
	if IsMissing(err) {
		return "", nil
	}
	return revision, err
}

func compareAndSetDisplayName(ctx context.Context, tx *sql.Tx, current accountDisplayNameResult, input accountDisplayNameInput) (accountDisplayNameResult, error) {
	if current.ProfileRevision != input.Revision {
		return accountDisplayNameResult{}, ErrConflict
	}
	if current.DisplayName == input.DisplayName {
		return current, nil
	}
	current.DisplayName = input.DisplayName
	revision, err := writeAccountDisplayName(ctx, tx, current.AccountID, input.DisplayName)
	current.ProfileRevision = revision
	return current, err
}

func (a *API) updateOwnAccountDisplayName(w http.ResponseWriter, r *http.Request, actor Identity) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	var input accountDisplayNameInput
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if err := input.normalize(); err != nil {
		return err
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	digest, valid := tokenHash(token)
	if !valid {
		return ErrUnauthorized
	}
	var updated Identity
	_, err := runGameREST(a, r, actor, "accounts.update", DisplayNameHookInput{input.DisplayName},
		func(ctx context.Context, projected DisplayNameHookInput) (AccountHookView, error) {
			input.DisplayName = projected.DisplayName
			if err := input.normalize(); err != nil {
				return AccountHookView{}, err
			}
			var err error
			updated, err = a.applyOwnAccountDisplayName(ctx, actor, digest, input)
			return accountHookView(updated.Account), err
		})
	return Respond(w, updated, err)
}

func (a *API) applyOwnAccountDisplayName(ctx context.Context, actor Identity, digest [32]byte,
	input accountDisplayNameInput) (Identity, error) {
	return InTx(ctx, a.store, func(tx *sql.Tx) (Identity, error) {
		user := Identity{SessionID: actor.SessionID, Scope: actor.Scope}
		err := tx.QueryRowContext(ctx, `SELECT id, email, username, display_name, role, guest, profile_revision::text
			FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL
			AND (banned_until IS NULL OR banned_until <= statement_timestamp()) FOR NO KEY UPDATE`, actor.ID).
			Scan(&user.ID, &user.Email, &user.Username, &user.DisplayName, &user.Role, &user.Guest, &user.ProfileRevision)
		if IsMissing(err) {
			return Identity{}, ErrUnauthorized
		}
		if err != nil {
			return Identity{}, err
		}
		if err := lockAccessSession(ctx, tx, user, digest); err != nil {
			return Identity{}, err
		}
		result, err := compareAndSetDisplayName(ctx, tx, accountDisplayNameResult{
			AccountID: user.ID, DisplayName: user.DisplayName, ProfileRevision: user.ProfileRevision,
		}, input)
		user.DisplayName, user.ProfileRevision = result.DisplayName, result.ProfileRevision
		return user, err
	})
}

func (a *API) updateOperatorAccountDisplayName(w http.ResponseWriter, r *http.Request, actor Identity) error {
	account := r.PathValue("account")
	if !ValidKey(account, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	if account == actor.ID {
		return ErrForbidden
	}
	var body struct {
		accountDisplayNameInput
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &body); err != nil {
		return err
	}
	if err := body.normalize(); err != nil {
		return err
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	digest, valid := tokenHash(token)
	if !valid {
		return ErrUnauthorized
	}
	ctx := r.Context()
	current := accountDisplayNameResult{AccountID: account}
	guard := func(tx *sql.Tx) error {
		pair := orderedPair(actor.ID, account)
		if err := lockAccounts(ctx, tx, pair.first, pair.second); err != nil {
			return err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, accountProfileWritePermission); err != nil {
			return err
		}
		if err := lockAccessSession(ctx, tx, actor, digest); err != nil {
			return err
		}
		var role Role
		err := tx.QueryRowContext(ctx, `SELECT role, display_name, profile_revision::text FROM accounts WHERE id = $1`, account).
			Scan(&role, &current.DisplayName, &current.ProfileRevision)
		if err == nil && role != Player {
			return ErrForbidden
		}
		return err
	}
	updated, err := recordOperatorChange(ctx, a.store, actor, accountProfileWritePermission, r.Header.Get("Idempotency-Key"),
		"update_account_profile", account, body.Reason, body.accountDisplayNameInput, func(tx *sql.Tx) (accountDisplayNameResult, error) {
			return compareAndSetDisplayName(ctx, tx, current, body.accountDisplayNameInput)
		}, guard)
	return Respond(w, updated, err)
}
