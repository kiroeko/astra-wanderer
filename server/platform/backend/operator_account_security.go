package backend

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
)

const revokeGameSessionsPermission = "accounts.sessions.revoke"
const unlinkPlatformPermission = "accounts.identity.unlink"

type operatorPlatformBinding struct {
	Provider   string `json:"provider"`
	ExternalID string `json:"external_id"`
	Revision   string `json:"revision"`
	Enabled    bool   `json:"enabled"`
}

type operatorAccessReceipt struct {
	RevokedSessions int64 `json:"revoked_sessions"`
}

func (a *API) registerOperatorAccountSecurityRoutes(path string) {
	a.operator("GET "+path+"/platform-identities", "accounts.identity", a.operatorPlatformBindings)
	a.operator("DELETE "+path+"/platform-identities/{provider}", unlinkPlatformPermission, a.operatorUnlinkPlatform)
	a.operator("POST "+path+"/game-sessions/revoke", revokeGameSessionsPermission, a.operatorRevokeGameSessions)
	a.registerOperatorGameSessionRoutes(path + "/game-sessions")
}

func (a *API) operatorPlatformBindings(w http.ResponseWriter, r *http.Request, actor Identity) error {
	account := r.PathValue("account")
	if !ValidKey(account, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	ctx := r.Context()
	bindings, err := InTx(ctx, a.store, func(tx *sql.Tx) ([]operatorPlatformBinding, error) {
		if err := requireOperatorPermissions(ctx, tx, actor, "accounts.identity"); err != nil {
			return nil, err
		}
		bindings, err := a.readOperatorPlatformBindings(ctx, tx, account)
		if err != nil {
			return nil, err
		}
		return bindings, writeCompletedAudit(ctx, tx, actor.ID, "inspect_platform_identities", account, struct{}{})
	})
	return Respond(w, struct {
		Bindings []operatorPlatformBinding `json:"bindings"`
	}{bindings}, err)
}

func (a *API) readOperatorPlatformBindings(ctx context.Context, tx *sql.Tx, account string) ([]operatorPlatformBinding, error) {
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(p.provider_key, ''), COALESCE(p.external_id, ''), COALESCE(p.revision, '')
		FROM accounts a LEFT JOIN platform_identities p ON p.account_id = a.id
		WHERE a.id = $1 AND a.deletion_requested_at IS NULL ORDER BY p.provider_key`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bindings := make([]operatorPlatformBinding, 0)
	found := false
	for rows.Next() {
		found = true
		var binding operatorPlatformBinding
		if err := rows.Scan(&binding.Provider, &binding.ExternalID, &binding.Revision); err != nil {
			return nil, err
		}
		if binding.Provider == "" {
			continue
		}
		binding.Enabled = a.platforms[binding.Provider].IdentityVerifier != nil
		bindings = append(bindings, binding)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotFound
	}
	return bindings, nil
}

func (a *API) operatorUnlinkPlatform(w http.ResponseWriter, r *http.Request, actor Identity) error {
	provider := r.PathValue("provider")
	var input struct {
		Reason   string `json:"reason"`
		Revision string `json:"revision"`
	}
	if err := ReadJSON(w, r, &input); err != nil || !ValidKey(provider, 24) || !validOperatorID(input.Revision) {
		return ErrInvalid
	}
	audit := map[string]string{"provider": provider, "revision": input.Revision}
	receipt, err := a.changeOperatorGameAccess(r, actor, unlinkPlatformPermission, "unlink_platform_identity", input.Reason, audit,
		func(ctx context.Context, tx *sql.Tx, account string) (int64, error) {
			return unlinkPlatformInTx(ctx, tx, account, provider, input.Revision)
		})
	return Respond(w, receipt, err)
}

func (a *API) operatorRevokeGameSessions(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	receipt, err := a.changeOperatorGameAccess(r, actor, revokeGameSessionsPermission, "revoke_game_sessions", input.Reason, nil,
		func(ctx context.Context, tx *sql.Tx, account string) (int64, error) {
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET room_access_generation = room_access_generation + 1 WHERE id = $1`, account); err != nil {
				return 0, err
			}
			return revokeGameSessions(ctx, tx, account, "")
		})
	return Respond(w, receipt, err)
}

func (a *API) changeOperatorGameAccess(r *http.Request, actor Identity, permission, action, reason string, input any,
	change func(context.Context, *sql.Tx, string) (int64, error)) (operatorAccessReceipt, error) {
	account := r.PathValue("account")
	if !ValidKey(account, 64) || r.URL.RawQuery != "" {
		return operatorAccessReceipt{}, ErrInvalid
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return operatorAccessReceipt{}, err
	}
	ctx := r.Context()
	guard := func(tx *sql.Tx) error {
		return lockOperatorGameAccess(ctx, tx, actor, account, permission, access)
	}
	receipt, err := recordOperatorChange(ctx, a.store, actor, permission, r.Header.Get("Idempotency-Key"), action, account,
		reason, input, func(tx *sql.Tx) (operatorAccessReceipt, error) {
			count, err := change(ctx, tx, account)
			return operatorAccessReceipt{RevokedSessions: count}, err
		}, guard)
	if err == nil {
		a.expediteRoomAccessCleanup(ctx, account)
	}
	return receipt, err
}

func lockOperatorGameAccess(ctx context.Context, tx *sql.Tx, actor Identity, account, permission string, access [32]byte) error {
	if err := canManageAccount(ctx, tx, actor, account); err != nil {
		return err
	}
	if err := requireOperatorPermissions(ctx, tx, actor, permission); err != nil {
		return err
	}
	return lockAccessSession(ctx, tx, actor, access)
}

func requestBearerHash(r *http.Request) ([32]byte, error) {
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	hash, valid := tokenHash(token)
	if !valid {
		return hash, ErrUnauthorized
	}
	return hash, nil
}

func revokeGameSessions(ctx context.Context, tx *sql.Tx, account, provider string) (int64, error) {
	var count int64
	err := tx.QueryRowContext(ctx, `WITH targets AS MATERIALIZED (
		SELECT id, revoked_at IS NULL AS active FROM auth_sessions WHERE account_id = $1 AND scope = 'game'
		AND ($2 = '' AND revoked_at IS NULL OR $2 <> '' AND platform_key = $2 AND NOT room_access_revoked)
		ORDER BY id FOR UPDATE
	), revoked AS (
		UPDATE auth_sessions s SET revoked_at = COALESCE(s.revoked_at, statement_timestamp()), room_access_revoked = TRUE
		FROM targets t WHERE t.id = s.id RETURNING s.id, t.active
	), offline AS (
		DELETE FROM account_presence p USING revoked WHERE p.session_id = revoked.id
	)
	SELECT COUNT(*) FILTER (WHERE active) FROM revoked`, account, provider).Scan(&count)
	if err != nil {
		return 0, err
	}
	return count, markRoomAccessChange(ctx, tx, account)
}
