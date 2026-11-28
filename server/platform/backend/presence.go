package backend

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxPresenceFollows = 64

type PresenceStatus struct {
	AccountID string `json:"account_id"`
	Online    bool   `json:"online"`
	Text      string `json:"text,omitempty"`
}

func (s *Store) Heartbeat(ctx context.Context, user Identity) error {
	return heartbeat(ctx, s.db, user)
}

func heartbeat(ctx context.Context, db liveWriter, user Identity) error {
	_, err := db.ExecContext(ctx, `INSERT INTO account_presence (session_id, account_id, expires_at)
		VALUES (?, ?, UTC_TIMESTAMP(6) + INTERVAL 45 SECOND)
		ON DUPLICATE KEY UPDATE expires_at = UTC_TIMESTAMP(6) + INTERVAL 45 SECOND`, user.SessionID, user.ID)
	return err
}

func checkPresenceSession(ctx context.Context, db rowQuery, user Identity) error {
	if user.Scope != "game" || !ValidKey(user.SessionID, 64) {
		return ErrUnauthorized
	}
	var found string
	err := db.QueryRowContext(ctx, `SELECT s.id FROM auth_sessions s JOIN accounts a ON a.id = s.account_id
		WHERE s.id = ? AND s.account_id = ? AND s.scope = 'game' AND s.revoked_at IS NULL
		AND s.access_expires > UTC_TIMESTAMP(6) AND (a.banned_until IS NULL OR a.banned_until <= UTC_TIMESTAMP(6))`,
		user.SessionID, user.ID).Scan(&found)
	if IsMissing(err) {
		return ErrUnauthorized
	}
	return err
}

// FollowPresence adds one currently authorized friend to this game session.
// Following the same friend twice leaves a single watch.
func (s *Store) FollowPresence(ctx context.Context, user Identity, target string) error {
	return s.changeRelationship(ctx, user.ID, target, func(tx *sql.Tx, pair relationship) error {
		if err := checkPresenceSession(ctx, tx, user); err != nil {
			return err
		}
		if err := ensureUnblocked(ctx, tx, pair); err != nil {
			return err
		}
		friend, err := isFriend(ctx, tx, pair)
		if err != nil {
			return err
		}
		if !friend {
			return ErrForbidden
		}
		var count int
		var already bool
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(target_id = ?), 0)
			FROM presence_follows WHERE session_id = ?`, target, user.SessionID).Scan(&count, &already); err != nil || already {
			return err
		}
		if count >= maxPresenceFollows {
			return ErrConflict
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO presence_follows (session_id, watcher_id, target_id) VALUES (?, ?, ?)`,
			user.SessionID, user.ID, target)
		return err
	})
}

func (s *Store) UnfollowPresence(ctx context.Context, user Identity, target string) error {
	if !ValidKey(target, 64) || target == user.ID {
		return ErrInvalid
	}
	if err := checkPresenceSession(ctx, s.db, user); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM presence_follows WHERE session_id = ? AND watcher_id = ? AND target_id = ?`,
		user.SessionID, user.ID, target)
	return err
}

func removePresenceFollows(ctx context.Context, tx *sql.Tx, pair relationship) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM presence_follows WHERE (watcher_id = ? AND target_id = ?)
		OR (watcher_id = ? AND target_id = ?)`, pair.first, pair.second, pair.second, pair.first)
	return err
}

// SetPresenceStatus publishes the session's status and renews its heartbeat.
// An empty value clears the text while keeping the session online.
func (s *Store) SetPresenceStatus(ctx context.Context, user Identity, text string) error {
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > 160 || strings.IndexFunc(text, unicode.IsControl) >= 0 {
		return ErrInvalid
	}
	text = strings.TrimSpace(text)
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := checkPresenceSession(ctx, tx, user); err != nil {
			return struct{}{}, err
		}
		if err := heartbeat(ctx, tx, user); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO presence_statuses (session_id, status_text) VALUES (?, ?)
			ON DUPLICATE KEY UPDATE status_text = ?, updated_at = UTC_TIMESTAMP(6)`, user.SessionID, text, text)
		return struct{}{}, err
	})
	return err
}

func (s *Store) LeavePresence(ctx context.Context, user Identity) error {
	if err := checkPresenceSession(ctx, s.db, user); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM account_presence WHERE session_id = ? AND account_id = ?`, user.SessionID, user.ID)
	return err
}

func (s *Store) FollowedPresence(ctx context.Context, user Identity) ([]PresenceStatus, error) {
	if err := checkPresenceSession(ctx, s.db, user); err != nil {
		return nil, err
	}
	snapshots, err := s.presenceSnapshots(ctx, []string{user.SessionID})
	status := snapshots[user.SessionID]
	if status == nil {
		status = []PresenceStatus{}
	}
	return status, err
}

func (s *Store) presenceSnapshots(ctx context.Context, sessions []string) (map[string][]PresenceStatus, error) {
	snapshots := make(map[string][]PresenceStatus, len(sessions))
	for batch := range slices.Chunk(sessions, 128) {
		if err := s.readPresence(ctx, batch, snapshots); err != nil {
			return nil, err
		}
	}
	return snapshots, nil
}

func (s *Store) readPresence(ctx context.Context, sessions []string, snapshots map[string][]PresenceStatus) error {
	query := `SELECT f.session_id, a.id, ` + onlineSQL + `, COALESCE((
		SELECT st.status_text FROM account_presence p
		JOIN auth_sessions current_session ON current_session.id = p.session_id
		JOIN presence_statuses st ON st.session_id = p.session_id
		WHERE p.account_id = a.id AND p.expires_at > UTC_TIMESTAMP(6)
		AND current_session.scope = 'game' AND current_session.revoked_at IS NULL
		AND current_session.access_expires > UTC_TIMESTAMP(6)
		ORDER BY st.updated_at DESC, st.session_id LIMIT 1), '')
		FROM presence_follows f
		JOIN auth_sessions watcher ON watcher.id = f.session_id AND watcher.account_id = f.watcher_id
		JOIN accounts a ON a.id = f.target_id
		JOIN friendships r ON r.first_id = LEAST(f.watcher_id, f.target_id)
			AND r.second_id = GREATEST(f.watcher_id, f.target_id)
		WHERE f.session_id IN (` + strings.Repeat("?,", len(sessions)-1) + `?)
		AND watcher.scope = 'game' AND watcher.revoked_at IS NULL AND watcher.access_expires > UTC_TIMESTAMP(6)
		AND (a.banned_until IS NULL OR a.banned_until <= UTC_TIMESTAMP(6))
		AND NOT EXISTS (SELECT 1 FROM account_blocks b WHERE (b.blocker_id = f.watcher_id AND b.target_id = f.target_id)
			OR (b.blocker_id = f.target_id AND b.target_id = f.watcher_id))
		ORDER BY f.session_id, a.id`
	args := make([]any, len(sessions))
	for i, session := range sessions {
		args[i] = session
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var session string
		var item PresenceStatus
		if err := rows.Scan(&session, &item.AccountID, &item.Online, &item.Text); err != nil {
			return err
		}
		snapshots[session] = append(snapshots[session], item)
	}
	return rows.Err()
}

func (a *API) registerPresenceRoutes() {
	a.Protect("GET /v1/presence/follows", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		status, err := a.store.FollowedPresence(r.Context(), user)
		return Respond(w, status, err)
	})
	a.Protect("PUT /v1/presence/follows/{account}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return emptyResponse(w, a.store.FollowPresence(r.Context(), user, r.PathValue("account")))
	})
	a.Protect("DELETE /v1/presence/follows/{account}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return emptyResponse(w, a.store.UnfollowPresence(r.Context(), user, r.PathValue("account")))
	})
	a.Protect("PUT /v1/presence/status", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Text *string `json:"text"`
		}
		if err := ReadJSON(w, r, &input); err != nil || input.Text == nil {
			return ErrInvalid
		}
		return emptyResponse(w, a.store.SetPresenceStatus(r.Context(), user, *input.Text))
	})
	a.Protect("DELETE /v1/presence", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return emptyResponse(w, a.store.LeavePresence(r.Context(), user))
	})
}
