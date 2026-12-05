package backend

import (
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/presence"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (a *API) setWorldVisitPolicy(w http.ResponseWriter, r *http.Request, user Identity) error {
	world, ctx := r.PathValue("world"), r.Context()
	var input struct {
		Policy worlds.VisitPolicy `json:"policy"`
	}
	if !ValidKey(world, 64) || ReadJSON(w, r, &input) != nil || !input.Policy.Valid() {
		return ErrInvalid
	}
	departures, err := InTx(ctx, a.store, func(tx *sql.Tx) ([]worldDeparture, error) {
		locked, err := worlds.VisitPolicyLockedTx(ctx, tx, world, user.ID)
		if err != nil {
			return nil, err
		}
		if locked {
			return nil, admission.ErrVisitsClosed
		}
		return admission.SetVisitPolicyTx(ctx, tx, world, user.ID, input.Policy)
	})
	if err != nil {
		return visitRequestError(err)
	}
	for _, guest := range departures {
		if err := a.rooms.releaseWorldDeparture(ctx, world, guest); err != nil {
			return err
		}
	}
	current, err := a.store.personalWorld(ctx, world, user.ID)
	return Respond(w, current, err)
}

func (a *API) resolveWorldVisitRequest(w http.ResponseWriter, r *http.Request, user Identity) error {
	world, applicant, mapKey := r.PathValue("world"), r.PathValue("account"), r.PathValue("map")
	var input struct {
		Allow *bool `json:"allow"`
	}
	if !ValidKey(world, 64) || !ValidKey(applicant, 64) || ReadJSON(w, r, &input) != nil || input.Allow == nil {
		return ErrInvalid
	}
	if mapKey != "" {
		if _, err := a.personalMapOwnedBy(r, user.ID); err != nil {
			return err
		}
	}
	_, err := InTx(r.Context(), a.store, func(tx *sql.Tx) (struct{}, error) {
		ctx := r.Context()
		if *input.Allow {
			var mode string
			if err := tx.QueryRowContext(ctx, `SELECT mode_key FROM world_states WHERE id=$1 AND owner_id=$2`, world, user.ID).
				Scan(&mode); err != nil {
				return struct{}{}, err
			}
			if a.rooms.modes[mode].RequireOnlineOwnerForVisitors {
				if err := lockGameSession(ctx, tx, user); err != nil {
					return struct{}{}, err
				}
				if err := presence.Renew(ctx, tx, user.ID, user.SessionID); err != nil {
					return struct{}{}, err
				}
			}
		}
		if err := admission.ResolveVisitTx(ctx, tx, world, user.ID, applicant, mapKey, *input.Allow); err != nil {
			return struct{}{}, err
		}
		if *input.Allow && mapKey == "" && a.worldVisitApproved != nil {
			session, err := admission.ApprovedVisitSessionTx(ctx, tx, world, applicant)
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, a.worldVisitApproved(ctx, tx, world, applicant, session)
		}
		return struct{}{}, nil
	})
	return emptyResponse(w, visitRequestError(err))
}

func (a *API) cancelWorldVisitRequest(w http.ResponseWriter, r *http.Request, user Identity) error {
	world, mapKey := r.PathValue("world"), r.PathValue("map")
	if !ValidKey(world, 64) || mapKey != "" && !ValidKey(mapKey, 64) {
		return ErrInvalid
	}
	return emptyResponse(w, admission.CancelVisitRequest(r.Context(), a.store.db, world, user.ID, mapKey))
}

func visitRequestError(err error) error {
	switch {
	case IsMissing(err):
		return ErrNotFound
	default:
		return seatError(err)
	}
}
