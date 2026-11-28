package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
)

type operatorFactorPolicy struct {
	Required bool `json:"required"`
	Enabled  bool `json:"enabled"`
}

// changeFactorPolicy serializes policy changes, resets and new operator
// sessions on the same account row. A reset always requires re-enrollment.
func (s *Store) changeFactorPolicy(ctx context.Context, actor Identity, target string, required *bool) (operatorFactorPolicy, error) {
	if !ValidKey(target, 64) {
		return operatorFactorPolicy{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (operatorFactorPolicy, error) {
		if roleLevel(actor.Role) < roleLevel(Admin) || actor.Scope != "operator" {
			return operatorFactorPolicy{}, ErrForbidden
		}
		if err := canManageAccount(ctx, tx, actor, target); err != nil {
			return operatorFactorPolicy{}, err
		}
		var targetRole Role
		if err := tx.QueryRowContext(ctx, "SELECT role FROM accounts WHERE id = $1", target).Scan(&targetRole); err != nil {
			return operatorFactorPolicy{}, err
		}
		if roleLevel(targetRole) < roleLevel(Moderator) {
			return operatorFactorPolicy{}, ErrForbidden
		}
		factor, err := readOperatorFactor(ctx, tx, target)
		if err != nil {
			return operatorFactorPolicy{}, err
		}
		policy := operatorFactorPolicy{Required: true}
		action := "reset_operator_mfa"
		if required != nil {
			policy = operatorFactorPolicy{Required: *required, Enabled: factor.enabled}
			if factor.required == policy.Required {
				return policy, nil
			}
			action = "require_operator_mfa"
		} else {
			if _, err := tx.ExecContext(ctx, "DELETE FROM operator_factors WHERE account_id = $1", target); err != nil {
				return operatorFactorPolicy{}, err
			}
			if factor.required && len(factor.seed) == 0 {
				return policy, nil
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE accounts SET operator_mfa_required = $1 WHERE id = $2", policy.Required, target); err != nil {
			return operatorFactorPolicy{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = statement_timestamp()
			WHERE account_id = $1 AND scope = 'operator' AND revoked_at IS NULL`, target); err != nil {
			return operatorFactorPolicy{}, err
		}
		data, err := json.Marshal(policy)
		if err != nil {
			return operatorFactorPolicy{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
			VALUES ($1, $2, $3, 'success', $4, statement_timestamp())`, actor.ID, action, target, data)
		return policy, err
	})
}

func (a *API) registerOperatorFactorManagement() {
	const path = "/v1/admin/accounts/{account}/mfa"
	a.operator("PATCH "+path, "accounts.mfa", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		if a.operatorMFA == nil {
			return errOperatorMFAUnavailable
		}
		var input struct {
			Required *bool `json:"required"`
		}
		if err := ReadJSON(w, r, &input); err != nil || input.Required == nil {
			return ErrInvalid
		}
		policy, err := a.store.changeFactorPolicy(r.Context(), actor, r.PathValue("account"), input.Required)
		return Respond(w, policy, err)
	})
	a.operator("DELETE "+path, "accounts.mfa", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		if a.operatorMFA == nil {
			return errOperatorMFAUnavailable
		}
		policy, err := a.store.changeFactorPolicy(r.Context(), actor, r.PathValue("account"), nil)
		return Respond(w, policy, err)
	})
}
