package backend

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

func (a *API) registerSaveSlotRoutes() {
	a.Protect("GET /v1/save-slots/{slot}", a.readAccountSaveSlot)
	a.Protect("PUT /v1/save-slots/{slot}", a.putAccountSaveSlot)
	a.Protect("DELETE /v1/save-slots/{slot}", a.deleteAccountSaveSlot)
}

func (a *API) readAccountSaveSlot(w http.ResponseWriter, r *http.Request, user Identity) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	slot, err := parseSaveSlot(r.PathValue("slot"))
	if err != nil {
		return err
	}
	save, err := runGameREST(a, r, user, "save_slots.read", SaveSlotHookInput{slot},
		func(ctx context.Context, projected SaveSlotHookInput) (SaveSlot, error) {
			if projected.Slot != slot {
				return SaveSlot{}, ErrInvalid
			}
			return a.store.ReadSaveSlot(ctx, user.ID, slot)
		})
	return respondSaveSlot(w, save, err)
}

func (a *API) putAccountSaveSlot(w http.ResponseWriter, r *http.Request, user Identity) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	slot, err := parseSaveSlot(r.PathValue("slot"))
	if err != nil {
		return err
	}
	var input struct {
		Revision string          `json:"revision"`
		Value    json.RawMessage `json:"value"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if len(input.Value) == 0 {
		return ErrInvalid
	}
	operation := SaveSlotWriteHookInput{SaveSlotHookInput{slot}, input.Revision, input.Value}
	save, err := runGameREST(a, r, user, "save_slots.write", operation,
		func(ctx context.Context, projected SaveSlotWriteHookInput) (SaveSlot, error) {
			if projected.Slot != slot || projected.Revision != input.Revision {
				return SaveSlot{}, ErrInvalid
			}
			return a.store.PutSaveSlot(ctx, user.ID, slot, input.Revision, projected.Value)
		})
	return respondSaveSlot(w, save, err)
}

func respondSaveSlot(w http.ResponseWriter, save SaveSlot, err error) error {
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(save)
	return nil
}

func (a *API) deleteAccountSaveSlot(w http.ResponseWriter, r *http.Request, user Identity) error {
	slot, err := parseSaveSlot(r.PathValue("slot"))
	if err != nil {
		return err
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	revisions := query["revision"]
	if err != nil || len(query) != 1 || len(revisions) != 1 || revisions[0] == "" {
		return ErrInvalid
	}
	input := SaveSlotDeleteHookInput{SaveSlotHookInput{slot}, revisions[0]}
	err = runGameRESTEmpty(a, r, user, "save_slots.delete", input, func(ctx context.Context, projected SaveSlotDeleteHookInput) error {
		if projected != input {
			return ErrInvalid
		}
		return a.store.DeleteSaveSlot(ctx, user.ID, slot, revisions[0])
	})
	return emptyResponse(w, err)
}
