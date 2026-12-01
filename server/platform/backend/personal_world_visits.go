package backend

import (
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func (a *API) setWorldVisitPolicy(w http.ResponseWriter, r *http.Request, user Identity) error {
	world, ctx := r.PathValue("world"), r.Context()
	var input struct {
		Open *bool `json:"open"`
	}
	if !ValidKey(world, 64) || ReadJSON(w, r, &input) != nil || input.Open == nil {
		return ErrInvalid
	}
	departures, err := InTx(ctx, a.store, func(tx *sql.Tx) ([]worldDeparture, error) {
		return admission.SetVisitsOpenTx(ctx, tx, world, user.ID, *input.Open)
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
	world, applicant := r.PathValue("world"), r.PathValue("account")
	var input struct {
		Allow *bool `json:"allow"`
		Edit  bool  `json:"can_edit"`
	}
	if !ValidKey(world, 64) || !ValidKey(applicant, 64) || ReadJSON(w, r, &input) != nil || input.Allow == nil || input.Edit && !*input.Allow {
		return ErrInvalid
	}
	_, err := InTx(r.Context(), a.store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, admission.ResolveVisitTx(r.Context(), tx, world, user.ID, applicant, *input.Allow, input.Edit)
	})
	return emptyResponse(w, visitRequestError(err))
}

func (a *API) cancelWorldVisitRequest(w http.ResponseWriter, r *http.Request, user Identity) error {
	world := r.PathValue("world")
	if !ValidKey(world, 64) {
		return ErrInvalid
	}
	return emptyResponse(w, admission.CancelVisitRequest(r.Context(), a.store.db, world, user.ID))
}

func visitRequestError(err error) error {
	switch {
	case IsMissing(err):
		return ErrNotFound
	default:
		return seatError(err)
	}
}
