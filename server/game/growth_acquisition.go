package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"math"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

type acquisitionReceipt struct {
	CharacterID    string            `json:"character_id"`
	Template       string            `json:"template"`
	CopiesReceived int64             `json:"copies_received"`
	Created        bool              `json:"created"`
	Item           *assets.ItemStack `json:"item,omitempty"`
	Currency       string            `json:"currency,omitempty"`
	Points         int64             `json:"points,omitempty"`
	Delivery       *assets.Delivery  `json:"delivery,omitempty"`
}

func (s *Service) acquireGrowth(ctx context.Context, tx *sql.Tx, source characters.Profile, request, template string) (acquisitionReceipt, error) {
	spec, found := s.templates.lookup(template)
	if !found || spec.UnlockCost == nil {
		return acquisitionReceipt{}, postgres.ErrInvalid
	}
	backpack, err := spendGrowthMaterial(ctx, tx, source, request, *spec.UnlockCost)
	if err != nil {
		return acquisitionReceipt{}, err
	}
	return s.grantCharacter(ctx, tx, backpack, source.AccountID, "character-copy", request, spec)
}

func (s *Service) grantCharacter(ctx context.Context, tx *sql.Tx, backpack assets.Writer, account, source, request string, spec TemplateSpec) (acquisitionReceipt, error) {
	target, err := characters.LockFirstOfTemplate(ctx, tx, account, spec.Key)
	if err != nil && err != postgres.ErrNotFound {
		return acquisitionReceipt{}, err
	}
	if target.ID == "" {
		name := []rune(spec.Name)
		target, err = characters.Create(ctx, tx, account, string(name[:min(24, len(name))])+"-"+rand.Text()[:6], spec.Key, spec.Initial)
		if err != nil {
			return acquisitionReceipt{}, err
		}
		if err := grantAffinityCosmetics(ctx, tx, s.profiles, account, spec.AffinityUnlocks, 1); err != nil {
			return acquisitionReceipt{}, err
		}
		if s.objectives.tracksState(objectiveOwnedCharacters) {
			var owned int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM characters WHERE account_id=$1`, account).Scan(&owned); err != nil {
				return acquisitionReceipt{}, err
			}
			if err := s.objectives.recordState(ctx, tx, account, objectiveOwnedCharacters, owned); err != nil {
				return acquisitionReceipt{}, err
			}
		}
		return acquisitionReceipt{CharacterID: target.ID, Template: spec.Key, Created: true, CopiesReceived: 1}, nil
	}
	saved, err := readGrowthSave(target)
	if err != nil {
		return acquisitionReceipt{}, err
	}
	if saved.Growth.copiesReceived() == math.MaxInt64 {
		return acquisitionReceipt{}, postgres.ErrConflict
	}
	saved.Growth.DuplicateAcquisitions++
	receipt := acquisitionReceipt{CharacterID: target.ID, Template: spec.Key, CopiesReceived: saved.Growth.copiesReceived()}
	item := assets.ItemStack{Key: spec.ConstellationMaterial, Quantity: 1}
	var points assets.WalletAmounts
	if saved.Growth.DuplicateAcquisitions > maxRefinement {
		overflow := s.growth.DuplicateOverflow
		item.Key = overflow.DrawItem
		receipt.Currency = overflow.Currency
		points = assets.WalletAmounts{overflow.Currency: overflow.Points}
	}
	delivery, err := backpack.DeliverReward(ctx, assets.GoldCurrency, source, request, points, []assets.ItemStack{item})
	if err != nil {
		return acquisitionReceipt{}, err
	}
	if _, err := writeGrowthSave(ctx, tx, target, saved.Growth); err != nil {
		return acquisitionReceipt{}, err
	}
	receipt.Delivery = &delivery
	if len(delivery.Items) > 0 {
		receipt.Item = &delivery.Items[0]
	}
	receipt.Points = int64(delivery.Currencies[receipt.Currency])
	return receipt, nil
}

func (s *Service) increaseConstellation(ctx context.Context, tx *sql.Tx, character characters.Profile, request string) (growthView, error) {
	template, found := s.templates.lookup(character.Template)
	if !found || template.ConstellationMaterial == "" {
		return growthView{}, postgres.ErrInvalid
	}
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	if saved.Growth.Refinement >= maxRefinement {
		return growthView{}, errMaxRefinement
	}
	if int64(saved.Growth.Refinement) >= saved.Growth.DuplicateAcquisitions {
		return growthView{}, errGrowthMaterial
	}
	if _, err := spendGrowthMaterial(ctx, tx, character, request, assets.ItemStack{Key: template.ConstellationMaterial, Quantity: 1}); err != nil {
		return growthView{}, err
	}
	saved.Growth.Refinement++
	updated, err := writeGrowthSave(ctx, tx, character, saved.Growth)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated)
}
