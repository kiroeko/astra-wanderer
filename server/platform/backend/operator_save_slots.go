package backend

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

const (
	operatorSaveSlotWrite  = "write_account_save_slot"
	operatorSaveSlotDelete = "delete_account_save_slot"
)

func (a *API) registerOperatorSaveSlotRoutes(path string) {
	a.operator("GET "+path, "storage.read", a.listOperatorSaveSlots)
	path += "/{slot}"
	a.operator("GET "+path, "storage.read", a.readOperatorSaveSlot)
	a.operator("PUT "+path, "storage.write", a.putOperatorSaveSlot)
	a.operator("DELETE "+path, "storage.delete", a.deleteOperatorSaveSlot)
}

func (a *API) listOperatorSaveSlots(w http.ResponseWriter, r *http.Request, _ Identity) error {
	account := r.PathValue("account")
	if !ValidKey(account, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	slots, err := a.store.ListSaveSlots(r.Context(), account)
	return Respond(w, struct {
		Slots []SaveSlotMetadata `json:"slots"`
	}{slots}, err)
}

func (a *API) readOperatorSaveSlot(w http.ResponseWriter, r *http.Request, _ Identity) error {
	account, slot, err := operatorSaveSlotTarget(r)
	if err != nil {
		return err
	}
	value, err := a.store.ReadSaveSlot(r.Context(), account, slot)
	return Respond(w, struct {
		SaveSlot
		ValueJSON string `json:"value_json"`
	}{value, string(value.Value)}, err)
}

func (a *API) putOperatorSaveSlot(w http.ResponseWriter, r *http.Request, actor Identity) error {
	account, slot, err := operatorSaveSlotTarget(r)
	if err != nil {
		return err
	}
	var input struct {
		Revision *string         `json:"revision"`
		Value    json.RawMessage `json:"value"`
		Reason   string          `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if input.Revision == nil || (*input.Revision != "" && !validObjectRevision(*input.Revision)) {
		return ErrInvalid
	}
	value, err := storage.CompactSaveSlot(input.Value)
	if err != nil {
		return err
	}
	receipt, err := a.changeOperatorSaveSlot(r, actor, account, slot, *input.Revision, input.Reason, json.RawMessage(value))
	return Respond(w, receipt, err)
}

func (a *API) deleteOperatorSaveSlot(w http.ResponseWriter, r *http.Request, actor Identity) error {
	account, slot, err := operatorSaveSlotTarget(r)
	if err != nil {
		return err
	}
	var input struct {
		Revision string `json:"revision"`
		Reason   string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if !validObjectRevision(input.Revision) {
		return ErrInvalid
	}
	_, err = a.changeOperatorSaveSlot(r, actor, account, slot, input.Revision, input.Reason, nil)
	return emptyResponse(w, err)
}

func operatorSaveSlotTarget(r *http.Request) (string, int, error) {
	account := r.PathValue("account")
	if !ValidKey(account, 64) || r.URL.RawQuery != "" {
		return "", 0, ErrInvalid
	}
	slot, err := parseSaveSlot(r.PathValue("slot"))
	return account, slot, err
}

func (a *API) changeOperatorSaveSlot(r *http.Request, actor Identity, account string, slot int,
	revision, reason string, value json.RawMessage) (SaveSlotMetadata, error) {
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	access, valid := tokenHash(token)
	if !valid {
		return SaveSlotMetadata{}, ErrUnauthorized
	}
	permission, action := "storage.write", operatorSaveSlotWrite
	if value == nil {
		permission, action = "storage.delete", operatorSaveSlotDelete
	}
	ctx := r.Context()
	accounts := []string{actor.ID, account}
	slices.Sort(accounts)
	accounts = slices.Compact(accounts)
	guard := func(tx *sql.Tx) error {
		if err := lockAccounts(ctx, tx, accounts...); err != nil {
			return err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, permission); err != nil {
			return err
		}
		return lockAccessSession(ctx, tx, actor, access)
	}
	details := struct {
		Slot             int    `json:"slot"`
		PreviousRevision string `json:"previous_revision,omitempty"`
		Revision         string `json:"revision,omitempty"`
	}{Slot: slot, PreviousRevision: revision}
	// Bind the private value to the request without including it in the audit or receipt.
	return recordOperatorChangeWithFingerprint(ctx, a.store, actor, permission, r.Header.Get("Idempotency-Key"),
		action, account, reason, &details, value, nil, func(tx *sql.Tx) (SaveSlotMetadata, error) {
			writer, err := storage.LockSaveSlotsTx(ctx, tx, account)
			if err != nil {
				return SaveSlotMetadata{}, err
			}
			if value == nil {
				return SaveSlotMetadata{}, writer.Delete(ctx, slot, revision)
			}
			written, err := writer.Put(ctx, slot, revision, value)
			details.Revision = written.Revision
			return written.SaveSlotMetadata, err
		}, guard)
}
