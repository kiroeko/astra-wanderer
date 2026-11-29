package backend

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func (s *Store) revokeOperatorStaff(ctx context.Context, actor Identity, target string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		role, changed, err := staff.RevokeMemberTx(ctx, tx, actor, target)
		if err != nil || !changed {
			return struct{}{}, err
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
	const staffPath = "/v1/admin/staff"
	const invitations = staffPath + "/invitations"
	a.operator("GET "+staffPath, "staff.manage", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		after, limit, err := staffPageArgs(r)
		if err != nil {
			return err
		}
		page, err := staff.ListMembers(r.Context(), a.store.db, after, limit)
		return Respond(w, page, err)
	})
	a.operator("GET "+staffPath+"/{account}", "staff.manage", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id := r.PathValue("account")
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		member, err := staff.GetMember(r.Context(), a.store.db, id)
		return Respond(w, member, err)
	})
	a.operator("DELETE "+staffPath+"/{account}", "staff.manage", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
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
