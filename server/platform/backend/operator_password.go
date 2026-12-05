package backend

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/application/playeraccounts"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (a *API) issueOperatorPasswordReset(ctx context.Context, actor Identity, target string) (identity.OperatorPasswordReset, error) {
	if !ValidKey(target, 64) {
		return identity.OperatorPasswordReset{}, ErrInvalid
	}
	if actor.Scope != "operator" || actor.Role != Admin {
		return identity.OperatorPasswordReset{}, ErrForbidden
	}
	return InTx(ctx, a.store, func(tx *sql.Tx) (identity.OperatorPasswordReset, error) {
		if err := canManageAccount(ctx, tx, actor, target); err != nil {
			return identity.OperatorPasswordReset{}, err
		}
		result, err := identity.IssueOperatorPasswordReset(ctx, tx, target)
		if err != nil {
			return identity.OperatorPasswordReset{}, err
		}
		return result, writeCompletedAudit(ctx, tx, actor.ID, "issue_operator_password_reset", target, struct{}{})
	})
}

func (a *API) registerOperatorPasswordRoutes() {
	a.operator("POST /v1/admin/accounts/{account}/player-password", playeraccounts.ResetPasswordPermission, a.resetPlayerPassword)
	a.operator("POST /v1/admin/accounts/{account}/password-reset", "accounts.password", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		result, err := a.issueOperatorPasswordReset(r.Context(), actor, r.PathValue("account"))
		return Respond(w, result, err)
	})
	a.handle("POST /v1/admin/password-reset", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Code     string `json:"code"`
			Password string `json:"password"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, identity.RedeemOperatorPasswordReset(r.Context(), a.store.db, a.store.passwords, input.Code,
			input.Password, func(ctx context.Context, tx *sql.Tx, account string) error {
				return writeCompletedAudit(ctx, tx, account, "redeem_operator_password_reset", account, struct{}{})
			}))
	}))
}

func (a *API) resetPlayerPassword(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		Password string `json:"password"`
		Reason   string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	account, ctx := r.PathValue("account"), r.Context()
	err = playeraccounts.ResetPassword(ctx, a.store.db, a.store.passwords, actor, access, account,
		r.Header.Get("Idempotency-Key"), input.Reason, input.Password)
	if err == nil {
		a.expediteRoomAccessCleanup(ctx, account)
	}
	return emptyResponse(w, err)
}
