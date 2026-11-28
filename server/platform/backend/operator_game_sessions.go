package backend

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"
)

const readGameSessionsPermission = "accounts.sessions.read"
const disconnectGameSessionPermission = "accounts.sessions.disconnect"

type operatorGameSession struct {
	ID             string            `json:"session_id"`
	Platform       string            `json:"platform,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
	AccessExpires  time.Time         `json:"access_expires"`
	RefreshExpires time.Time         `json:"refresh_expires"`
	SSEConnections int               `json:"sse_connections"`
	Rooms          []gameSessionRoom `json:"rooms"`
}

type operatorGameSessionsPage struct {
	Sessions            []operatorGameSession `json:"sessions"`
	Next                string                `json:"next,omitempty"`
	ConnectionsComplete bool                  `json:"connections_complete"`
	UnavailableNodes    []string              `json:"unavailable_nodes,omitempty"`
}

func (a *API) registerOperatorGameSessionRoutes(path string) {
	a.operator("GET "+path, readGameSessionsPermission, a.operatorGameSessions)
	a.operator("POST "+path+"/{session}/disconnect", disconnectGameSessionPermission, a.operatorDisconnectGameSession)
	a.operator("POST "+path+"/{session}/revoke", revokeGameSessionsPermission, a.operatorRevokeGameSession)
}

func (a *API) operatorGameSessions(w http.ResponseWriter, r *http.Request, actor Identity) error {
	account := r.PathValue("account")
	if !ValidKey(account, 64) {
		return ErrInvalid
	}
	query, limit, err := keysetPageQuery(r)
	if err != nil {
		return err
	}
	scope := "operator-game-sessions:" + account
	after, err := parseKeysetCursor(scope, query.Get("after"))
	if err != nil {
		return err
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	page, err := InTx(ctx, a.store, func(tx *sql.Tx) (operatorGameSessionsPage, error) {
		if err := lockOperatorGameAccess(ctx, tx, actor, account, readGameSessionsPermission, access); err != nil {
			return operatorGameSessionsPage{}, err
		}
		return readOperatorGameSessions(ctx, tx, account, after, scope, limit)
	})
	if err != nil {
		return err
	}
	a.describeGameSessionConnections(ctx, account, &page)
	w.Header().Set("Cache-Control", "no-store")
	return Respond(w, page, nil)
}

func readOperatorGameSessions(ctx context.Context, tx *sql.Tx, account, after, scope string, limit int) (operatorGameSessionsPage, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(platform_key, ''), created_at, access_expires, refresh_expires
		FROM auth_sessions WHERE account_id = $1 AND scope = 'game' AND revoked_at IS NULL
		AND refresh_expires > statement_timestamp() AND id > $2 ORDER BY id LIMIT $3`, account, after, limit+1)
	if err != nil {
		return operatorGameSessionsPage{}, err
	}
	defer rows.Close()
	page := operatorGameSessionsPage{Sessions: make([]operatorGameSession, 0, limit), ConnectionsComplete: true}
	for rows.Next() {
		if len(page.Sessions) == limit {
			page.Next = keysetCursor(scope, page.Sessions[limit-1].ID)
			break
		}
		item := operatorGameSession{Rooms: []gameSessionRoom{}}
		if err := rows.Scan(&item.ID, &item.Platform, &item.CreatedAt, &item.AccessExpires, &item.RefreshExpires); err != nil {
			return operatorGameSessionsPage{}, err
		}
		page.Sessions = append(page.Sessions, item)
	}
	return page, rows.Err()
}

type operatorSessionDisconnectReceipt struct {
	AccountID        string                     `json:"account_id"`
	Captured         RealtimeDisconnectResult   `json:"captured"`
	Local            *realtimeDisconnectTargets `json:"local,omitempty"`
	LocalIncarnation string                     `json:"local_incarnation,omitempty"`
}

func (a *API) operatorDisconnectGameSession(w http.ResponseWriter, r *http.Request, actor Identity) error {
	target := realtimeSessionTarget{Account: r.PathValue("account"), Session: r.PathValue("session")}
	key := r.Header.Get("Idempotency-Key")
	if !target.valid() || r.URL.RawQuery != "" || !ValidKey(key, 96) {
		return ErrInvalid
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if !validOperatorReason(strings.TrimSpace(input.Reason)) {
		return ErrInvalid
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	guard := func(tx *sql.Tx) error {
		return lockOperatorGameAccess(ctx, tx, actor, target.Account, disconnectGameSessionPermission, access)
	}
	// Reject forbidden targets before probing hosts, and release account locks
	// during the probes. The audited transaction rechecks the same guard.
	if _, err := InTx(ctx, a.store, func(tx *sql.Tx) (struct{}, error) { return struct{}{}, guard(tx) }); err != nil {
		return err
	}
	work, cancel := context.WithTimeout(ctx, 3*time.Second)
	plan, captureErr := a.planRealtimeDisconnect(work, target)
	cancel()
	change := struct {
		Session string `json:"session_id"`
	}{target.Session}
	result, err := recordOperatorChange(ctx, a.store, actor, disconnectGameSessionPermission, key,
		"disconnect_game_session", target.Account, input.Reason, change, func(tx *sql.Tx) (operatorSessionDisconnectReceipt, error) {
			// A repeated request returns its original receipt even if the
			// captured hosts or login changed after the original commit.
			if captureErr != nil {
				return operatorSessionDisconnectReceipt{}, captureErr
			}
			receipt := operatorSessionDisconnectReceipt{AccountID: target.Account}
			if !plan.local.empty() {
				if err := checkRealtimeDisconnectSession(ctx, tx, target); err != nil {
					return operatorSessionDisconnectReceipt{}, err
				}
				receipt.Local = &plan.local
				receipt.LocalIncarnation = a.realtimeHTTP.incarnation()
				receipt.Captured = RealtimeDisconnectResult{len(plan.local.SSE), len(plan.local.GNS)}
				return receipt, nil
			}
			captured, err := enqueueRealtimeDisconnect(ctx, tx, target, DisconnectSessionRequested, plan.hosts)
			receipt.Captured = captured
			return receipt, err
		}, guard)
	if err != nil {
		return err
	}
	if result.Local != nil && result.LocalIncarnation == a.realtimeHTTP.incarnation() {
		// The receipt contains only the original physical links. A lost
		// response cannot make a replay disconnect a replacement link.
		local, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		if _, err := a.applyLocalRealtimeDisconnect(local, target, *result.Local, DisconnectSessionRequested); err != nil {
			return err
		}
	}
	return Respond(w, result.Captured, nil)
}

func (a *API) operatorRevokeGameSession(w http.ResponseWriter, r *http.Request, actor Identity) error {
	session := r.PathValue("session")
	if !ValidKey(session, 64) {
		return ErrInvalid
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	audit := struct {
		Session string `json:"session_id"`
	}{session}
	receipt, err := a.changeOperatorGameAccess(r, actor, revokeGameSessionsPermission, "revoke_game_session", input.Reason, audit,
		func(ctx context.Context, tx *sql.Tx, account string) (int64, error) {
			return revokeGameSession(ctx, tx, realtimeSessionTarget{account, session})
		})
	return Respond(w, receipt, err)
}

func revokeGameSession(ctx context.Context, tx *sql.Tx, target realtimeSessionTarget) (int64, error) {
	var active, seatRevoked bool
	err := tx.QueryRowContext(ctx, `WITH target AS MATERIALIZED (
		SELECT id, revoked_at IS NULL AS active, room_access_revoked FROM auth_sessions
		WHERE account_id = $1 AND id = $2 AND scope = 'game' FOR UPDATE
	), revoked AS (
		UPDATE auth_sessions s SET revoked_at = COALESCE(s.revoked_at, statement_timestamp()), room_access_revoked = TRUE
		FROM target t WHERE s.id = t.id AND (t.active OR NOT t.room_access_revoked) RETURNING s.id
	), offline AS (
		DELETE FROM account_presence p USING revoked WHERE p.session_id = revoked.id
	) SELECT active, room_access_revoked FROM target`, target.Account, target.Session).Scan(&active, &seatRevoked)
	if IsMissing(err) {
		return 0, ErrNotFound
	}
	if err != nil || !active && seatRevoked {
		return 0, err
	}
	var count int64
	if active {
		count = 1
	}
	return count, markRoomAccessChange(ctx, tx, target.Account)
}
