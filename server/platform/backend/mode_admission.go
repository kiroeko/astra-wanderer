package backend

import (
	"context"
	"database/sql"
	"maps"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func (r *Rooms) checkModeAdmission(ctx context.Context, mode string) error {
	if r.store == nil {
		return nil
	}
	return admission.Check(ctx, r.store.db, mode)
}

func (a *API) registerModeAdmission() {
	a.operator("GET /v1/admin/runtime-settings/modes", "runtime.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		modes := slices.Sorted(maps.Keys(a.rooms.modes))
		known, err := admission.List(r.Context(), a.store.db, modes)
		if err != nil {
			return err
		}
		states := make([]admission.State, 0, len(modes))
		for _, mode := range modes {
			state, found := known[mode]
			if !found {
				state = admission.State{Mode: mode}
			}
			states = append(states, state)
		}
		return Respond(w, states, nil)
	})
	a.operator("PUT /v1/admin/runtime-settings/modes/{mode}", "runtime.write", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		mode := r.PathValue("mode")
		if _, exists := a.rooms.modes[mode]; !exists {
			return ErrNotFound
		}
		var input struct {
			Paused *bool  `json:"paused"`
			Reason string `json:"reason"`
		}
		if err := ReadJSON(w, r, &input); err != nil || input.Paused == nil {
			return ErrInvalid
		}
		state, err := recordOperatorChange(r.Context(), a.store, actor, "runtime.write", r.Header.Get("Idempotency-Key"),
			"set_mode_admission", mode, input.Reason, map[string]bool{"paused": *input.Paused},
			func(tx *sql.Tx) (admission.State, error) { return admission.Set(r.Context(), tx, mode, *input.Paused) })
		if err == nil && !state.Paused {
			a.matcher.requestSweep()
		}
		return Respond(w, state, err)
	})
}
