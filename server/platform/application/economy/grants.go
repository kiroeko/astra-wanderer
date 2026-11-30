package economy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type NotifyGrant func(context.Context, *sql.Tx, string, assets.GrantReceipt) error

type Administration struct {
	db          *sql.DB
	currency    string
	notifyGrant NotifyGrant
}

func NewAdministration(db *sql.DB, currency string, notify NotifyGrant) (*Administration, error) {
	if db == nil || !assets.ValidCurrency(currency) {
		return nil, errors.New("asset administration requires PostgreSQL and a reward currency")
	}
	return &Administration{db: db, currency: currency, notifyGrant: notify}, nil
}

func (s *Administration) Grant(ctx context.Context, actor identity.Identity, access [32]byte, character, request string, input assets.Grant) (assets.GrantReceipt, error) {
	if !keys.Valid(character, 64) || !keys.Valid(request, 64) {
		return assets.GrantReceipt{}, postgres.ErrInvalid
	}
	input, err := input.Normalize()
	if err != nil {
		return assets.GrantReceipt{}, AssetError(err)
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (assets.GrantReceipt, error) {
		if err := staff.RequireTx(ctx, tx, actor, "characters.grant"); err != nil {
			return assets.GrantReceipt{}, err
		}
		characters := []string{character}
		owners, err := CharacterOwners(ctx, tx, characters)
		if err != nil {
			return assets.GrantReceipt{}, err
		}
		if err := LockAccounts(ctx, tx, nil, nil, []string{actor.ID, owners[character]}); err != nil {
			return assets.GrantReceipt{}, err
		}
		if err := staff.RequireTx(ctx, tx, actor, "characters.grant"); err != nil {
			return assets.GrantReceipt{}, err
		}
		if err := identity.LockAccessSession(ctx, tx, actor, access); err != nil {
			return assets.GrantReceipt{}, err
		}
		writer, err := assets.LockCharacterTx(ctx, tx, character)
		if err != nil {
			return assets.GrantReceipt{}, err
		}
		receipt, created, err := writer.PostGrant(ctx, s.currency, actor.ID, request, input)
		if err != nil || !created {
			return receipt, AssetError(err)
		}
		if err := staff.WriteCompletedAuditTx(ctx, tx, actor.ID, "grant_assets", receipt.CharacterID, receipt); err != nil {
			return receipt, err
		}
		if s.notifyGrant == nil {
			return receipt, nil
		}
		return receipt, s.notifyGrant(ctx, tx, owners[character], receipt)
	})
}
