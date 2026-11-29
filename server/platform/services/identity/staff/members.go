package staff

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type Member struct {
	identity.Account
	BannedUntil          *time.Time `json:"banned_until"`
	ACLTemplate          string     `json:"acl_template,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	MFAEnabled           bool       `json:"mfa_enabled"`
	MFARequired          bool       `json:"mfa_required"`
	PasswordResetPending bool       `json:"password_reset_pending"`
}

const operatorStaffQuery = `SELECT a.id, a.email, a.username, a.display_name, a.role, a.banned_until, COALESCE(a.operator_acl_key, ''), a.created_at,
	COALESCE(f.enabled, FALSE), a.operator_mfa_required, p.account_id IS NOT NULL
	FROM accounts a LEFT JOIN operator_factors f ON f.account_id = a.id
	LEFT JOIN operator_password_resets p ON p.account_id = a.id WHERE a.role IN ('moderator', 'operator', 'admin')`

func scanOperatorStaff(row interface{ Scan(...any) error }) (Member, error) {
	var staff Member
	err := row.Scan(&staff.ID, &staff.Email, &staff.Username, &staff.DisplayName, &staff.Role, &staff.BannedUntil, &staff.ACLTemplate, &staff.CreatedAt,
		&staff.MFAEnabled, &staff.MFARequired, &staff.PasswordResetPending)
	if isMissing(err) {
		err = ErrNotFound
	}
	return staff, err
}

type MemberPage struct {
	Staff []Member `json:"staff"`
	Next  string   `json:"next,omitempty"`
}

func ListMembers(ctx context.Context, db *sql.DB, after string, limit int) (MemberPage, error) {
	if after != "" && !keys.Valid(after, 64) || limit < 1 || limit > 100 {
		return MemberPage{}, ErrInvalid
	}
	rows, err := db.QueryContext(ctx, operatorStaffQuery+` AND a.id > $1 ORDER BY a.id LIMIT $2`, after, limit+1)
	if err != nil {
		return MemberPage{}, err
	}
	defer rows.Close()
	page := MemberPage{Staff: make([]Member, 0, limit)}
	for rows.Next() {
		member, err := scanOperatorStaff(rows)
		if err != nil {
			return MemberPage{}, err
		}
		if len(page.Staff) == limit {
			page.Next = page.Staff[limit-1].ID
			break
		}
		page.Staff = append(page.Staff, member)
	}
	return page, rows.Err()
}

func GetMember(ctx context.Context, db *sql.DB, id string) (Member, error) {
	if !keys.Valid(id, 64) {
		return Member{}, ErrInvalid
	}
	return scanOperatorStaff(db.QueryRowContext(ctx, operatorStaffQuery+` AND a.id = $1`, id))
}

// RevokeMemberTx erases the console-specific credentials and policies in
// the same transaction as the demotion. Game identity and sessions are separate.
func RevokeMemberTx(ctx context.Context, tx *sql.Tx, actor identity.Identity, target string) (identity.Role, bool, error) {
	if !keys.Valid(target, 64) {
		return "", false, ErrInvalid
	}
	if err := LockManagedAccountTx(ctx, tx, actor, target); err != nil {
		return "", false, err
	}
	var role identity.Role
	var hasConsoleState bool
	if err := tx.QueryRowContext(ctx, `SELECT a.role, a.operator_acl_key IS NOT NULL OR a.operator_mfa_required
			OR a.operator_password_failures > 0 OR EXISTS (SELECT 1 FROM operator_factors f WHERE f.account_id = a.id)
			OR EXISTS (SELECT 1 FROM operator_password_resets p WHERE p.account_id = a.id)
			FROM accounts a WHERE a.id = $1`, target).Scan(&role, &hasConsoleState); err != nil {
		return "", false, err
	}
	if role == identity.Player && !hasConsoleState {
		return "", false, nil
	}
	queries := []string{
		`UPDATE accounts SET role = 'player', operator_acl_key = NULL, operator_mfa_required = FALSE,
				operator_password_failures = 0, operator_password_window = NULL, operator_password_lock = NULL WHERE id = $1`,
		`DELETE FROM operator_factors WHERE account_id = $1`,
		`DELETE FROM operator_password_resets WHERE account_id = $1`,
		`UPDATE auth_sessions SET revoked_at = statement_timestamp() WHERE account_id = $1 AND scope = 'operator' AND revoked_at IS NULL`,
	}
	for _, query := range queries {
		if _, err := tx.ExecContext(ctx, query, target); err != nil {
			return "", false, err
		}
	}
	return role, true, nil
}
