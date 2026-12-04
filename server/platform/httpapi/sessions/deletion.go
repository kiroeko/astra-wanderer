package sessions

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
)

func RegisterDeletion(public httpapi.Public, player httpapi.Player, service *deletion.Service,
	run httpapi.GameOperation[httpapi.EmptyInput, deletion.Status]) error {
	if public == nil || player == nil || service == nil {
		return errors.New("account deletion requires public and player policies and a deletion service")
	}
	player("DELETE /v1/accounts/me", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			identity.AccountProofInput
			ConfirmAccountID string `json:"confirm_account_id"`
			DeletionKey      string `json:"deletion_key"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		receipt, valid := credentials.TokenHash(input.DeletionKey)
		if !valid || input.ConfirmAccountID != user.ID {
			return httpjson.ErrInvalid
		}
		access, err := httpapi.BearerHash(r)
		if err != nil {
			return err
		}
		proof, err := service.VerifyProof(r.Context(), user, access, input.AccountProofInput)
		if err != nil {
			return err
		}
		status, err := run.Invoke(r.Context(), user, httpapi.EmptyInput{},
			func(ctx context.Context, _ httpapi.EmptyInput) (deletion.Status, error) {
				return service.Request(ctx, proof, receipt)
			})
		if err != nil {
			return err
		}
		w.Header().Set("Cache-Control", "no-store")
		httpjson.Write(w, http.StatusAccepted, status)
		return nil
	})
	public("GET /v1/account-deletions/current", func(w http.ResponseWriter, r *http.Request) error {
		receipt, valid := deletionReceipt(r)
		if !valid {
			return deletion.ErrNotFound
		}
		status, err := service.ByReceipt(r.Context(), receipt)
		w.Header().Set("Cache-Control", "no-store")
		return httpjson.OK(w, status, err)
	})
	public("POST /v1/account-deletions/current/cancel", func(w http.ResponseWriter, r *http.Request) error {
		receipt, valid := deletionReceipt(r)
		if !valid {
			return deletion.ErrNotFound
		}
		var input identity.AccountProofInput
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		status, err := service.Cancel(r.Context(), receipt, input)
		w.Header().Set("Cache-Control", "no-store")
		return httpjson.OK(w, status, err)
	})
	return nil
}

func deletionReceipt(r *http.Request) ([32]byte, bool) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	receipt, valid := credentials.TokenHash(token)
	return receipt, found && strings.EqualFold(scheme, "Bearer") && valid
}
