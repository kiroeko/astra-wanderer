package economy

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

const (
	AnnotationPermission      = "characters.ledger.annotate"
	assetLedgerAnnotateAction = "append_asset_ledger_annotation"
)

// AppendTrustedAnnotation records trusted metadata against a committed
// transaction. Retries use the same character, entry, source and request key.
func (s *Administration) AppendTrustedAnnotation(ctx context.Context, character string, ledgerID uint64, source, request string,
	metadata json.RawMessage,
) (assets.LedgerAnnotation, error) {
	if !assets.ValidAnnotationTarget(character, ledgerID) || !keys.Valid(source, 64) || !keys.Valid(request, 96) ||
		!assets.ValidAnnotationMetadata(metadata) {
		return assets.LedgerAnnotation{}, postgres.ErrInvalid
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (assets.LedgerAnnotation, error) {
		owner, err := ledgerAnnotationOwner(ctx, tx, character, ledgerID)
		if err != nil {
			return assets.LedgerAnnotation{}, err
		}
		if err := LockAccounts(ctx, tx, nil, nil, []string{owner}); err != nil {
			return assets.LedgerAnnotation{}, err
		}
		annotation, _, err := assets.AppendLedgerAnnotation(ctx, tx, ledgerID, "runtime", source, request, "", metadata)
		return annotation, AssetError(err)
	})
}

// LedgerAnnotations lists notes on one committed transaction, newest first.
func (s *Administration) LedgerAnnotations(ctx context.Context, actor identity.Identity, character string, ledgerID uint64, after string,
	limit int,
) (assets.LedgerAnnotationPage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return assets.LedgerAnnotationPage{}, err
	}
	defer tx.Rollback()
	if actor.ID != "" {
		if err := staff.RequireTx(ctx, tx, actor, "characters.read"); err != nil {
			return assets.LedgerAnnotationPage{}, err
		}
	}
	if !assets.ValidAnnotationTarget(character, ledgerID) {
		return assets.LedgerAnnotationPage{}, postgres.ErrInvalid
	}
	assetOwner, _, err := assets.InventoryOwner(ctx, tx, character)
	if err != nil {
		return assets.LedgerAnnotationPage{}, err
	}
	selection, err := assets.PrepareLedgerAnnotations(assetOwner, ledgerID, after, limit)
	if err != nil {
		return assets.LedgerAnnotationPage{}, AssetError(err)
	}
	if _, err := ledgerAnnotationOwner(ctx, tx, character, ledgerID); err != nil {
		return assets.LedgerAnnotationPage{}, err
	}
	page, err := selection.Read(ctx, tx)
	if err != nil {
		return assets.LedgerAnnotationPage{}, err
	}
	return page, tx.Commit()
}

func ledgerAnnotationOwner(ctx context.Context, tx *sql.Tx, character string, ledgerID uint64) (string, error) {
	assetOwner, _, err := assets.InventoryOwner(ctx, tx, character)
	if err != nil {
		return "", err
	}
	var owner string
	err = tx.QueryRowContext(ctx, `SELECT a.id FROM asset_ledger l
		JOIN characters c ON c.id = l.character_id JOIN accounts a ON a.id = c.account_id
		WHERE l.id = $1 AND l.character_id = $2 AND a.deletion_requested_at IS NULL`, int64(ledgerID), assetOwner).Scan(&owner)
	if postgres.IsMissing(err) {
		return "", postgres.ErrNotFound
	}
	return owner, err
}

func (s *Administration) Annotate(ctx context.Context, actor identity.Identity, access [32]byte,
	character string, ledger uint64, request, reason string, metadata json.RawMessage) (assets.LedgerAnnotation, error) {
	reason = strings.TrimSpace(reason)
	if !assets.ValidAnnotationTarget(character, ledger) || !keys.Valid(request, 96) || !staff.ValidReason(reason) || !assets.ValidAnnotationMetadata(metadata) {
		return assets.LedgerAnnotation{}, postgres.ErrInvalid
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (assets.LedgerAnnotation, error) {
		if err := staff.RequireTx(ctx, tx, actor, "characters.read"); err != nil {
			return assets.LedgerAnnotation{}, err
		}
		owner, err := ledgerAnnotationOwner(ctx, tx, character, ledger)
		if err != nil {
			return assets.LedgerAnnotation{}, err
		}
		if err := LockAccounts(ctx, tx, nil, nil, []string{owner, actor.ID}); err != nil {
			return assets.LedgerAnnotation{}, err
		}
		if err := staff.RequireTx(ctx, tx, actor, "characters.read", AnnotationPermission); err != nil {
			return assets.LedgerAnnotation{}, err
		}
		if err := identity.LockAccessSession(ctx, tx, actor, access); err != nil {
			return assets.LedgerAnnotation{}, err
		}
		annotation, changed, err := assets.AppendLedgerAnnotation(ctx, tx, ledger, "operator", actor.ID, request, reason, metadata)
		if err != nil || !changed {
			return annotation, AssetError(err)
		}
		return annotation, staff.WriteCompletedAuditTx(ctx, tx, actor.ID, assetLedgerAnnotateAction, character, struct {
			LedgerID     uint64 `json:"ledger_id,string"`
			AnnotationID uint64 `json:"annotation_id,string"`
			Request      string `json:"request_key"`
			Reason       string `json:"reason"`
		}{ledger, annotation.ID, request, reason})
	})
}
