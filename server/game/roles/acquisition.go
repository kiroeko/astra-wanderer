package roles

import (
	"context"
	"crypto/rand"
	"database/sql"
	"math"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

type DuplicateOverflowSpec struct {
	DrawItem string `json:"draw_item"`
	Currency string `json:"currency"`
	Points   int64  `json:"points"`
}

type AcquisitionReceipt struct {
	CharacterID    string            `json:"character_id"`
	Template       string            `json:"template"`
	CopiesReceived int64             `json:"copies_received"`
	Created        bool              `json:"created"`
	Item           *assets.ItemStack `json:"item,omitempty"`
	Currency       string            `json:"currency,omitempty"`
	Points         int64             `json:"points,omitempty"`
	Delivery       *assets.Delivery  `json:"delivery,omitempty"`
}

func (receipt AcquisitionReceipt) RewardCurrency() assets.WalletAmounts {
	if receipt.Points == 0 {
		return nil
	}
	return assets.WalletAmounts{receipt.Currency: receipt.Points}
}

func (receipt *AcquisitionReceipt) ApplyDelivery(delivery assets.Delivery) {
	if len(delivery.Mail) != 0 {
		receipt.Item, receipt.Points = nil, 0
	}
}

// AcquireTx applies the character change and describes any
// converted assets. The caller delivers those assets in the same transaction.
func AcquireTx(ctx context.Context, tx *sql.Tx, account string, spec TemplateSpec, overflow DuplicateOverflowSpec) (AcquisitionReceipt, error) {
	target, err := characters.LockFirstOfTemplate(ctx, tx, account, spec.Key)
	if err != nil && err != postgres.ErrNotFound {
		return AcquisitionReceipt{}, err
	}
	if target.ID == "" {
		name := []rune(spec.Name)
		target, err = characters.Create(ctx, tx, account, string(name[:min(24, len(name))])+"-"+rand.Text()[:6], spec.Key, spec.Initial)
		if err != nil {
			return AcquisitionReceipt{}, err
		}
		return AcquisitionReceipt{CharacterID: target.ID, Template: spec.Key, Created: true, CopiesReceived: 1}, nil
	}
	saved, err := Read(target)
	if err != nil {
		return AcquisitionReceipt{}, err
	}
	if saved.Growth.CopiesReceived() == math.MaxInt64 {
		return AcquisitionReceipt{}, postgres.ErrConflict
	}
	saved.Growth.DuplicateAcquisitions++
	receipt := AcquisitionReceipt{CharacterID: target.ID, Template: spec.Key, CopiesReceived: saved.Growth.CopiesReceived()}
	receipt.Item = &assets.ItemStack{Key: spec.ConstellationMaterial, Quantity: 1}
	if saved.Growth.DuplicateAcquisitions > MaxConstellations {
		receipt.Item.Key = overflow.DrawItem
		receipt.Currency, receipt.Points = overflow.Currency, overflow.Points
	}
	if _, err := WriteGrowthTx(ctx, tx, target, saved.Growth); err != nil {
		return AcquisitionReceipt{}, err
	}
	return receipt, nil
}
