package backend

import (
	"context"
	"database/sql"
	"errors"
	"github.com/kiroeko/astra-wanderer/server/platform/application/accountretirement"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
)

type AccountPurgeGameData = accountretirement.PurgeData
type AccountDeletionStatus = deletion.Status

var errAccountExportTooLarge = &HTTPError{Status: http.StatusRequestEntityTooLarge, Code: "account_export_too_large", Message: "account export exceeds the document budget"}

func (a *API) registerAccountDataRoutes(allowSelfDeletion bool) error {
	public := func(pattern string, handler httpapi.Endpoint) {
		a.handle(pattern, a.rateAuth(handler))
	}
	player := func(pattern string, handler httpapi.AccountEndpoint) {
		public(pattern, func(w http.ResponseWriter, r *http.Request) error {
			user, err := a.authenticate(r, "game")
			if err != nil {
				return err
			}
			return handler(w, r, user)
		})
	}
	player("POST /v1/accounts/me/export", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input identity.AccountProofInput
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		select {
		case a.accountExports <- struct{}{}:
			defer func() { <-a.accountExports }()
		default:
			return errRateLimited
		}
		access, err := httpapi.BearerHash(r)
		if err != nil {
			return err
		}
		proof, err := a.deletions.VerifyProof(r.Context(), user, access, input)
		if err != nil {
			return err
		}
		data, err := a.store.exportAccount(r.Context(), user.ID, a.exportGameData, !a.disableAccountSaveSlots, func(ctx context.Context, tx *sql.Tx) error {
			return proof.CheckTx(ctx, tx, false)
		})
		if errors.Is(err, ErrAccountExportTooLarge) {
			return errAccountExportTooLarge
		}
		if err != nil {
			return err
		}
		return writeAccountExport(w, data)
	})
	if !allowSelfDeletion {
		return nil
	}
	return sessions.RegisterDeletion(public, player, a.deletions,
		func(ctx context.Context, user Identity, input EmptyOperationInput,
			execute func(context.Context, EmptyOperationInput) (AccountDeletionStatus, error)) (AccountDeletionStatus, error) {
			status, err := runGameOperation(a, ctx, user, "accounts.delete", input, execute)
			if err == nil {
				a.expediteRoomAccessCleanup(ctx, user.ID)
			}
			return status, err
		})
}
