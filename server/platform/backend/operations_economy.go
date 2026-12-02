package backend

import (
	"context"
	"database/sql"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type AssetChange = economyapp.AssetChange

func (s *Store) CharacterAssetLedger(ctx context.Context, character string, before uint64) ([]AssetChange, error) {
	return s.assetAdmin.CharacterLedger(ctx, character, before)
}

func notifyAssetGrant(ctx context.Context, tx *sql.Tx, recipient string, receipt assets.GrantReceipt) error {
	if receipt.Delivery != nil {
		return inbox.NotifyTx(ctx, tx, recipient, "grant/"+receipt.ID, "asset_grant", map[string]any{
			"character_id": receipt.CharacterID, "receipt_id": receipt.ID, "delivery": receipt.Delivery, "reason": receipt.Reason,
		})
	}
	return inbox.NotifyTx(ctx, tx, recipient, "grant/"+receipt.ID, "asset_grant", map[string]any{
		"character_id": receipt.CharacterID, "receipt_id": receipt.ID, "currencies": receipt.Currencies, "item": receipt.Item, "reason": receipt.Reason,
	})
}
