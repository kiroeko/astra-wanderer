package backend

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
)

type operatorStaff struct {
	ManagedAccount
	MFAEnabled           bool `json:"mfa_enabled"`
	MFARequired          bool `json:"mfa_required"`
	PasswordResetPending bool `json:"password_reset_pending"`
}

const operatorStaffQuery = `SELECT a.id, a.email, a.username, a.display_name, a.role, a.banned_until, COALESCE(a.operator_acl_key, ''), a.created_at,
	COALESCE(f.enabled, FALSE), a.operator_mfa_required, p.account_id IS NOT NULL
	FROM accounts a LEFT JOIN operator_factors f ON f.account_id = a.id
	LEFT JOIN operator_password_resets p ON p.account_id = a.id WHERE a.role IN ('moderator', 'operator', 'admin')`

func scanOperatorStaff(row interface{ Scan(...any) error }) (operatorStaff, error) {
	var staff operatorStaff
	err := row.Scan(&staff.ID, &staff.Email, &staff.Username, &staff.DisplayName, &staff.Role, &staff.BannedUntil, &staff.ACLTemplate, &staff.CreatedAt,
		&staff.MFAEnabled, &staff.MFARequired, &staff.PasswordResetPending)
	if IsMissing(err) {
		err = ErrNotFound
	}
	return staff, err
}

type operatorStaffPage struct {
	Staff []operatorStaff `json:"staff"`
	Next  string          `json:"next,omitempty"`
}

func (s *Store) listOperatorStaff(ctx context.Context, after string, limit int) (operatorStaffPage, error) {
	rows, err := s.db.QueryContext(ctx, operatorStaffQuery+` AND a.id > $1 ORDER BY a.id LIMIT $2`, after, limit+1)
	if err != nil {
		return operatorStaffPage{}, err
	}
	defer rows.Close()
	page := operatorStaffPage{Staff: make([]operatorStaff, 0, limit)}
	for rows.Next() {
		member, err := scanOperatorStaff(rows)
		if err != nil {
			return operatorStaffPage{}, err
		}
		if len(page.Staff) == limit {
			page.Next = page.Staff[limit-1].ID
			break
		}
		page.Staff = append(page.Staff, member)
	}
	return page, rows.Err()
}

// revokeOperatorStaff erases the console-specific credentials and policies in
// the same transaction as the demotion. Game identity and sessions are separate.
func (s *Store) revokeOperatorStaff(ctx context.Context, actor Identity, target string) error {
	if !ValidKey(target, 64) {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := canManageAccount(ctx, tx, actor, target); err != nil {
			return struct{}{}, err
		}
		var role Role
		var hasConsoleState bool
		if err := tx.QueryRowContext(ctx, `SELECT a.role, a.operator_acl_key IS NOT NULL OR a.operator_mfa_required
			OR a.operator_password_failures > 0 OR EXISTS (SELECT 1 FROM operator_factors f WHERE f.account_id = a.id)
			OR EXISTS (SELECT 1 FROM operator_password_resets p WHERE p.account_id = a.id)
			FROM accounts a WHERE a.id = $1`, target).Scan(&role, &hasConsoleState); err != nil {
			return struct{}{}, err
		}
		if role == Player && !hasConsoleState {
			return struct{}{}, nil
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
				return struct{}{}, err
			}
		}
		return struct{}{}, writeCompletedAudit(ctx, tx, actor.ID, "revoke_operator_staff", target, map[string]Role{"previous_role": role})
	})
	return err
}

func staffPageArgs(r *http.Request) (string, int, error) {
	query := r.URL.Query()
	after := query.Get("after")
	limit := 100
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			return "", 0, ErrInvalid
		}
		limit = parsed
	}
	if after != "" && !ValidKey(after, 64) {
		return "", 0, ErrInvalid
	}
	return after, limit, nil
}

func (a *API) registerOperatorStaff() {
	const staff = "/v1/admin/staff"
	const invitations = staff + "/invitations"
	a.operator("GET "+staff, "staff.manage", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		after, limit, err := staffPageArgs(r)
		if err != nil {
			return err
		}
		page, err := a.store.listOperatorStaff(r.Context(), after, limit)
		return Respond(w, page, err)
	})
	a.operator("GET "+staff+"/{account}", "staff.manage", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id := r.PathValue("account")
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		member, err := scanOperatorStaff(a.store.db.QueryRowContext(r.Context(), operatorStaffQuery+` AND a.id = $1`, id))
		return Respond(w, member, err)
	})
	a.operator("DELETE "+staff+"/{account}", "staff.manage", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		return emptyResponse(w, a.store.revokeOperatorStaff(r.Context(), actor, r.PathValue("account")))
	})
	a.operator("GET "+invitations, "staff.manage", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		after, limit, err := staffPageArgs(r)
		if err != nil {
			return err
		}
		page, err := a.store.listOperatorInvitations(r.Context(), after, limit)
		return Respond(w, page, err)
	})
	a.operator("POST "+invitations, "staff.manage", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		var input operatorInvitationInput
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		if input.MFARequired && a.operatorMFA == nil {
			return errOperatorMFAUnavailable
		}
		grant, err := a.store.inviteOperator(r.Context(), actor, input)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, grant)
		return nil
	})
	a.operator("DELETE "+invitations+"/{invitation}", "staff.manage", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		return emptyResponse(w, a.store.revokeOperatorInvitation(r.Context(), actor, r.PathValue("invitation")))
	})
	a.handle("POST "+invitations+"/redeem", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Code     string `json:"code"`
			Password string `json:"password"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, a.store.redeemOperatorInvitation(r.Context(), input.Code, input.Password, a.operatorMFA != nil))
	}))
}
