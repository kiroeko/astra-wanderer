package game

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

const playerProfilePermission = "accounts.profile.write"

func (s *Service) RegisterProfileOperators(register httpapi.Operator) {
	const path = "/v1/admin/accounts/{account}/player-profile"
	register("PUT "+path+"/signature-reset", playerProfilePermission, s.resetPlayerSignature)
	register("PUT "+path+"/cosmetics/{kind}/{item}", playerProfilePermission, s.grantPlayerCosmetic)
}

func (s *Service) resetPlayerSignature(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	return s.modifyPlayerProfile(w, r, actor, "reset_player_signature", nil, func(tx *sql.Tx, account string) error {
		_, err := tx.ExecContext(r.Context(), "UPDATE player_profiles SET signature='' WHERE account_id=$1", account)
		return err
	})
}

func (s *Service) grantPlayerCosmetic(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	kind, item := r.PathValue("kind"), r.PathValue("item")
	input := struct {
		Kind string `json:"kind"`
		Item string `json:"item"`
	}{kind, item}
	return s.modifyPlayerProfile(w, r, actor, "grant_player_cosmetic", input, func(tx *sql.Tx, account string) error {
		return s.profiles.grant(r.Context(), tx, account, kind, item)
	})
}

func (s *Service) modifyPlayerProfile(w http.ResponseWriter, r *http.Request, actor identity.Identity, action string, change any,
	apply func(*sql.Tx, string) error) error {
	account := r.PathValue("account")
	if !keys.Valid(account, 64) || account == actor.ID {
		return postgres.ErrInvalid
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	hash, err := httpapi.BearerHash(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	guard := func(tx *sql.Tx) error {
		ordered := []string{actor.ID, account}
		slices.Sort(ordered)
		if err := identity.LockAccounts(ctx, tx, ordered...); err != nil {
			return err
		}
		if err := staff.RequireTx(ctx, tx, actor, playerProfilePermission); err != nil {
			return err
		}
		if err := identity.LockAccessSession(ctx, tx, actor, hash); err != nil {
			return err
		}
		_, err := readPlayerCard(ctx, tx, account)
		return err
	}
	receipt, err := staff.RecordChangeWithFingerprint(ctx, s.Store.DB(), actor, playerProfilePermission,
		r.Header.Get("Idempotency-Key"), action, account, input.Reason, change, nil, nil,
		func(tx *sql.Tx) (PlayerProfileCard, error) {
			if err := apply(tx, account); err != nil {
				return PlayerProfileCard{}, err
			}
			return readPlayerCard(ctx, tx, account)
		}, guard)
	return httpjson.OK(w, receipt, err)
}

// Profile configuration is part of the game catalog. Moderators can only
// grant cosmetics registered in that catalog.
func (s *Service) UnlockProfileCosmeticTx(ctx context.Context, tx *sql.Tx, account, kind, item string) error {
	return s.profiles.grant(ctx, tx, account, kind, item)
}
