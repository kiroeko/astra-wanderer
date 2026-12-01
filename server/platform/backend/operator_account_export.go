package backend

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

func (a *API) exportOperatorAccount(w http.ResponseWriter, r *http.Request, actor Identity) error {
	target := r.PathValue("account")
	if !ValidKey(target, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &body); err != nil {
		return err
	}
	reason := strings.TrimSpace(body.Reason)
	if !validOperatorReason(reason) {
		return ErrInvalid
	}
	select {
	case a.accountExports <- struct{}{}:
		defer func() { <-a.accountExports }()
	default:
		return errRateLimited
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	digest, valid := tokenHash(token)
	if !valid {
		return ErrUnauthorized
	}
	check := func(ctx context.Context, tx *sql.Tx) error {
		return checkOperatorAccountExport(ctx, tx, actor, target, digest)
	}
	ctx := r.Context()
	data, err := a.store.exportAccount(ctx, target, a.exportGameData, !a.disableAccountSaveSlots, check)
	if errors.Is(err, ErrAccountExportTooLarge) {
		return errAccountExportTooLarge
	}
	if err != nil {
		return err
	}

	// Revalidate the exact session and target before recording the export. A
	// snapshot may outlive a session revocation or a concurrent player deletion.
	_, err = InTx(ctx, a.store, func(tx *sql.Tx) (struct{}, error) {
		if err := check(ctx, tx); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writeCompletedAudit(ctx, tx, actor.ID, "export_player_account", target,
			struct {
				Reason        string `json:"reason"`
				FormatVersion uint32 `json:"format_version"`
			}{reason, data.FormatVersion})
	})
	if err != nil {
		return err
	}
	return writeAccountExport(w, data)
}

func checkOperatorAccountExport(ctx context.Context, tx *sql.Tx, actor Identity, target string, digest [32]byte) error {
	if err := requireOperatorPermissions(ctx, tx, actor, "accounts.export"); err != nil {
		return err
	}
	var session string
	err := tx.QueryRowContext(ctx, `SELECT id FROM auth_sessions WHERE id = $1 AND account_id = $2 AND scope = 'operator'
		AND access_hash = $3 AND revoked_at IS NULL AND access_expires > statement_timestamp()`,
		actor.SessionID, actor.ID, digest[:]).Scan(&session)
	if IsMissing(err) {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	var role Role
	err = tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL`, target).Scan(&role)
	if IsMissing(err) {
		return ErrNotFound
	}
	if err == nil && role != Player {
		return ErrForbidden
	}
	return err
}
