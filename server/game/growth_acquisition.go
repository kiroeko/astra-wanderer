package game

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func (s *Service) acquireGrowth(ctx context.Context, tx *sql.Tx, source characters.Profile, request, template string) (roles.AcquisitionReceipt, error) {
	spec, found := s.templates.Lookup(template)
	if !found || spec.UnlockCost == nil {
		return roles.AcquisitionReceipt{}, postgres.ErrInvalid
	}
	backpack, err := spendGrowthMaterial(ctx, tx, source, request, *spec.UnlockCost)
	if err != nil {
		return roles.AcquisitionReceipt{}, err
	}
	receipt, err := s.recordCharacterAcquisition(ctx, tx, source.AccountID, spec)
	if err != nil || receipt.Item == nil {
		return receipt, err
	}
	delivery, err := backpack.DeliverReward(ctx, assets.GoldCurrency, "character-copy", request,
		receipt.RewardCurrency(), []assets.ItemStack{*receipt.Item})
	if err != nil {
		return roles.AcquisitionReceipt{}, err
	}
	receipt.Delivery = &delivery
	receipt.ApplyDelivery(delivery)
	return receipt, nil
}

// Acquisition, cosmetics and objective progress share the caller's transaction.
func (s *Service) recordCharacterAcquisition(ctx context.Context, tx *sql.Tx, account string, spec roles.TemplateSpec) (roles.AcquisitionReceipt, error) {
	receipt, err := roles.AcquireTx(ctx, tx, account, spec, s.growth.DuplicateOverflow)
	if err != nil || !receipt.Created {
		return receipt, err
	}
	if err := grantAffinityCosmetics(ctx, tx, s.profiles, account, spec.AffinityUnlocks, 1); err != nil {
		return roles.AcquisitionReceipt{}, err
	}
	if s.objectives.TracksState(objectives.OwnedCharacters) {
		var owned int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM characters WHERE account_id=$1`, account).Scan(&owned); err != nil {
			return roles.AcquisitionReceipt{}, err
		}
		if err := s.objectives.RecordStateTx(ctx, tx, account, objectives.OwnedCharacters, owned); err != nil {
			return roles.AcquisitionReceipt{}, err
		}
	}
	return receipt, nil
}

func (s *Service) increaseConstellation(ctx context.Context, tx *sql.Tx, character characters.Profile, request string) (growthView, error) {
	template, found := s.templates.Lookup(character.Template)
	if !found || template.ConstellationMaterial == "" {
		return growthView{}, postgres.ErrInvalid
	}
	saved, err := roles.Read(character)
	if err != nil {
		return growthView{}, err
	}
	if saved.Growth.Refinement >= roles.MaxConstellations {
		return growthView{}, errMaxRefinement
	}
	if int64(saved.Growth.Refinement) >= saved.Growth.DuplicateAcquisitions {
		return growthView{}, errGrowthMaterial
	}
	if _, err := spendGrowthMaterial(ctx, tx, character, request, assets.ItemStack{Key: template.ConstellationMaterial, Quantity: 1}); err != nil {
		return growthView{}, err
	}
	saved.Growth.Refinement++
	updated, err := roles.WriteGrowthTx(ctx, tx, character, saved.Growth)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated)
}
