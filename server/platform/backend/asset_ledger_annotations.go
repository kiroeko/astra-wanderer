package backend

import (
	"context"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const assetLedgerAnnotatePermission = economy.AnnotationPermission
const assetLedgerAnnotateAction = "append_asset_ledger_annotation"

func (s *Store) AppendAssetLedgerAnnotation(ctx context.Context, character string, ledgerID uint64, source, request string,
	metadata json.RawMessage) (assets.LedgerAnnotation, error) {
	return s.assetAdmin.AppendTrustedAnnotation(ctx, character, ledgerID, source, request, metadata)
}

func (s *Store) AssetLedgerAnnotations(ctx context.Context, character string, ledgerID uint64, after string, limit int) (assets.LedgerAnnotationPage, error) {
	return s.assetAdmin.LedgerAnnotations(ctx, Identity{}, character, ledgerID, after, limit)
}
