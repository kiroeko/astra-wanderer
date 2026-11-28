package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

func roleLevel(role Role) int {
	switch role {
	case Moderator:
		return 1
	case Operator:
		return 2
	case Admin:
		return 3
	default:
		return 0
	}
}

type ManagedAccount struct {
	Account
	BannedUntil *time.Time `json:"banned_until"`
	ACLTemplate string     `json:"acl_template,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

type AuditEvent struct {
	ID        uint64          `json:"id"`
	ActorID   string          `json:"actor_id"`
	Actor     string          `json:"actor"`
	Action    string          `json:"action"`
	Target    string          `json:"target"`
	Outcome   string          `json:"outcome"`
	Details   json.RawMessage `json:"details"`
	CreatedAt time.Time       `json:"created_at"`
}

type auditFilter struct {
	Before uint64
	Actor  string
	Action string
	Target string
	From   time.Time
	Until  time.Time
	Limit  int
}

func (s *Store) adminAccounts(ctx context.Context, search string) ([]ManagedAccount, error) {
	search = strings.TrimSpace(search)
	if len(search) > 254 {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, email, display_name, role, banned_until, COALESCE(operator_acl_key, ''), created_at FROM accounts
		WHERE $1::text = '' OR id = $1 OR strpos(lower(display_name COLLATE "und-x-icu"), lower($1 COLLATE "und-x-icu")) > 0
		OR strpos(email, $1) > 0 ORDER BY created_at DESC, id LIMIT 100`,
		search)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ManagedAccount, 0)
	for rows.Next() {
		var item ManagedAccount
		if err := rows.Scan(&item.ID, &item.Email, &item.DisplayName, &item.Role, &item.BannedUntil, &item.ACLTemplate, &item.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) banAccount(ctx context.Context, actor Identity, target string, until *time.Time) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := canManageAccount(ctx, tx, actor, target); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET banned_until = $1 WHERE id = $2`, until, target); err != nil {
			return struct{}{}, err
		}
		if until != nil {
			_, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = statement_timestamp() WHERE account_id = $1
				AND revoked_at IS NULL`, target)
			return struct{}{}, err
		}
		return struct{}{}, nil
	})
	return err
}

func (s *Store) changeRole(ctx context.Context, actor Identity, target string, role Role) error {
	if role != Player && role != Moderator && role != Operator {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := canManageAccount(ctx, tx, actor, target); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET role = $1 WHERE id = $2`, role, target); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = statement_timestamp() WHERE account_id = $1
			AND scope = 'operator' AND revoked_at IS NULL`, target)
		return struct{}{}, err
	})
	return err
}

func canManageAccount(ctx context.Context, tx *sql.Tx, actor Identity, target string) error {
	if target == actor.ID {
		return ErrForbidden
	}
	pair := orderedPair(actor.ID, target)
	if err := lockAccounts(ctx, tx, pair.first, pair.second); err != nil {
		return err
	}
	var role, current Role
	if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1`, target).Scan(&role); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1`, actor.ID).Scan(&current); err != nil {
		return err
	}
	if current != actor.Role || roleLevel(current) <= roleLevel(role) {
		return ErrForbidden
	}
	return nil
}

func (s *Store) audit(ctx context.Context, user Identity, action, target string, details any, operation func() error) error {
	if len(target) > 160 {
		return ErrInvalid
	}
	data, err := json.Marshal(details)
	if err != nil {
		return err
	}
	var id uint64
	err = s.db.QueryRowContext(ctx, `INSERT INTO audit_log (actor_id, action, target, details) VALUES ($1, $2, $3, $4) RETURNING id`,
		user.ID, action, target, data).Scan(&id)
	if err != nil {
		return err
	}
	operationErr := operation()
	outcome := "success"
	if operationErr != nil {
		outcome = "failed"
	}
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, auditErr := s.db.ExecContext(settle, `UPDATE audit_log SET outcome = $1, completed_at = statement_timestamp() WHERE id = $2`, outcome, id)
	return errors.Join(operationErr, auditErr)
}

func writeCompletedAudit(ctx context.Context, tx *sql.Tx, actor, action, target string, details any) error {
	data, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, details, outcome, completed_at)
		VALUES ($1, $2, $3, $4, 'success', statement_timestamp())`, actor, action, target, data)
	return err
}

func validOperatorID(value string) bool { return len(value) == 26 && ValidKey(value, 26) }

func (s *Store) auditHistory(ctx context.Context, filter auditFilter) ([]AuditEvent, error) {
	if filter.Limit < 1 || filter.Limit > 100 || filter.Actor != "" && !ValidKey(filter.Actor, 64) ||
		filter.Action != "" && !ValidKey(filter.Action, 64) || len(filter.Target) > 160 ||
		!filter.From.IsZero() && !filter.Until.IsZero() && !filter.From.Before(filter.Until) {
		return nil, ErrInvalid
	}
	query := `SELECT l.id, l.actor_id, a.display_name, l.action, l.target, l.outcome, l.details, l.created_at
		FROM audit_log l JOIN accounts a ON a.id = l.actor_id WHERE TRUE`
	args := make([]any, 0, 7)
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	if filter.Before != 0 && filter.Before <= math.MaxInt64 {
		query += " AND l.id < " + bind(filter.Before)
	}
	if filter.Actor != "" {
		query += " AND l.actor_id = " + bind(filter.Actor)
	}
	if filter.Action != "" {
		query += " AND l.action = " + bind(filter.Action)
	}
	if filter.Target != "" {
		query += " AND l.target = " + bind(filter.Target)
	}
	if !filter.From.IsZero() {
		query += " AND l.created_at >= " + bind(filter.From.UTC())
	}
	if !filter.Until.IsZero() {
		query += " AND l.created_at < " + bind(filter.Until.UTC())
	}
	query += " ORDER BY l.id DESC LIMIT " + bind(filter.Limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]AuditEvent, 0)
	for rows.Next() {
		var event AuditEvent
		var details []byte
		if err := rows.Scan(&event.ID, &event.ActorID, &event.Actor, &event.Action, &event.Target, &event.Outcome, &details, &event.CreatedAt); err != nil {
			return nil, err
		}
		event.Details = json.RawMessage(details)
		list = append(list, event)
	}
	return list, rows.Err()
}

func (s *Store) adminChat(ctx context.Context) ([]ChatMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+chatColumns+` FROM chat_messages m JOIN accounts a ON a.id = m.sender_id
		WHERE m.removed_at IS NULL ORDER BY m.id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]ChatMessage, 0)
	for rows.Next() {
		message, err := scanChat(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, message)
	}
	return list, rows.Err()
}

func (s *Store) removeChat(ctx context.Context, id uint64) error {
	if id > math.MaxInt64 {
		return nil
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		var channel chatChannel
		err := tx.QueryRowContext(ctx, "SELECT scope, channel_key FROM chat_messages WHERE id = $1", id).Scan(&channel.scope, &channel.key)
		if IsMissing(err) {
			return struct{}{}, nil
		}
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, removeChatMessage(ctx, tx, channel, id)
	})
	return err
}
