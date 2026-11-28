package backend

import (
	"encoding/json"
	"net/http"
	"net/url"
)

func (a *API) registerSaveSlotRoutes() {
	a.Protect("GET /v1/save-slots", a.listAccountSaveSlots)
	a.Protect("GET /v1/save-slots/{slot}", a.readAccountSaveSlot)
	a.Protect("PUT /v1/save-slots/{slot}", a.putAccountSaveSlot)
	a.Protect("DELETE /v1/save-slots/{slot}", a.deleteAccountSaveSlot)
}

func (a *API) listAccountSaveSlots(w http.ResponseWriter, r *http.Request, user Identity) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	slots, err := a.store.ListSaveSlots(r.Context(), user.ID)
	return Respond(w, struct {
		Slots []SaveSlotMetadata `json:"slots"`
	}{Slots: slots}, err)
}

func (a *API) readAccountSaveSlot(w http.ResponseWriter, r *http.Request, user Identity) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	slot, err := parseSaveSlot(r.PathValue("slot"))
	if err != nil {
		return err
	}
	save, err := a.store.ReadSaveSlot(r.Context(), user.ID, slot)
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
	save, err := a.store.PutSaveSlot(r.Context(), user.ID, slot, input.Revision, input.Value)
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
	return emptyResponse(w, a.store.DeleteSaveSlot(r.Context(), user.ID, slot, revisions[0]))
}
