package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const (
	assetLedgerAnnotatePermission = "characters.ledger.annotate"
	assetLedgerAnnotateAction     = "append_asset_ledger_annotation"
)

// AppendAssetLedgerAnnotation records trusted metadata against a committed
// transaction. Retries use the same character, entry, source and request key.
func (s *Store) AppendAssetLedgerAnnotation(ctx context.Context, character string, ledgerID uint64, source, request string,
	metadata json.RawMessage,
) (assets.LedgerAnnotation, error) {
	if !assets.ValidAnnotationTarget(character, ledgerID) || !ValidKey(source, 64) || !ValidKey(request, 96) ||
		!assets.ValidAnnotationMetadata(metadata) {
		return assets.LedgerAnnotation{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (assets.LedgerAnnotation, error) {
		owner, err := ledgerAnnotationOwner(ctx, tx, character, ledgerID)
		if err != nil {
			return assets.LedgerAnnotation{}, err
		}
		if err := lockAccounts(ctx, tx, owner); err != nil {
			return assets.LedgerAnnotation{}, err
		}
		annotation, _, err := assets.AppendLedgerAnnotation(ctx, tx, ledgerID, "runtime", source, request, "", metadata)
		return annotation, assetError(err)
	})
}

// AssetLedgerAnnotations lists notes on one committed transaction, newest first.
func (s *Store) AssetLedgerAnnotations(ctx context.Context, character string, ledgerID uint64, after string, limit int) (assets.LedgerAnnotationPage, error) {
	return s.readAssetLedgerAnnotations(ctx, Identity{}, character, ledgerID, after, limit)
}

func (s *Store) readAssetLedgerAnnotations(ctx context.Context, actor Identity, character string, ledgerID uint64, after string,
	limit int,
) (assets.LedgerAnnotationPage, error) {
	selection, err := assets.PrepareLedgerAnnotations(character, ledgerID, after, limit)
	if err != nil {
		return assets.LedgerAnnotationPage{}, assetError(err)
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return assets.LedgerAnnotationPage{}, err
	}
	defer tx.Rollback()
	if actor.ID != "" {
		if err := requireOperatorPermissions(ctx, tx, actor, "characters.read"); err != nil {
			return assets.LedgerAnnotationPage{}, err
		}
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
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT a.id FROM asset_ledger l
		JOIN characters c ON c.id = l.character_id JOIN accounts a ON a.id = c.account_id
		WHERE l.id = $1 AND l.character_id = $2 AND a.deletion_requested_at IS NULL`, int64(ledgerID), character).Scan(&owner)
	if IsMissing(err) {
		return "", ErrNotFound
	}
	return owner, err
}

func (a *API) registerLedgerAnnotationRoutes() {
	const path = "/v1/admin/characters/{character}/ledger/{ledger}/annotations"
	a.operator("GET "+path, "characters.read", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		query, limit, err := keysetPageQuery(r)
		if err != nil {
			return err
		}
		ledger, err := assets.ParseAnnotationID(r.PathValue("ledger"))
		if err != nil {
			return assetError(err)
		}
		page, err := a.store.readAssetLedgerAnnotations(r.Context(), actor, r.PathValue("character"), uint64(ledger), query.Get("after"), limit)
		return Respond(w, page, err)
	})
	a.operator("POST "+path, assetLedgerAnnotatePermission, a.operatorAppendLedgerAnnotation)
}

func (a *API) operatorAppendLedgerAnnotation(w http.ResponseWriter, r *http.Request, actor Identity) error {
	ledger, err := assets.ParseAnnotationID(r.PathValue("ledger"))
	character, request := r.PathValue("character"), r.Header.Get("Idempotency-Key")
	if err != nil || !ValidKey(character, 64) || !ValidKey(request, 96) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	var input struct {
		Metadata json.RawMessage `json:"metadata"`
		Reason   string          `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	input.Reason = strings.TrimSpace(input.Reason)
	if !validOperatorReason(input.Reason) || !assets.ValidAnnotationMetadata(input.Metadata) {
		return ErrInvalid
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	access, ok := tokenHash(token)
	if !ok {
		return ErrUnauthorized
	}
	ctx := r.Context()
	annotation, err := InTx(ctx, a.store, func(tx *sql.Tx) (assets.LedgerAnnotation, error) {
		if err := requireOperatorPermissions(ctx, tx, actor, "characters.read"); err != nil {
			return assets.LedgerAnnotation{}, err
		}
		owner, err := ledgerAnnotationOwner(ctx, tx, character, uint64(ledger))
		if err != nil {
			return assets.LedgerAnnotation{}, err
		}
		pair := orderedPair(owner, actor.ID)
		if err := lockAccounts(ctx, tx, pair.first, pair.second); err != nil {
			return assets.LedgerAnnotation{}, err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, "characters.read", assetLedgerAnnotatePermission); err != nil {
			return assets.LedgerAnnotation{}, err
		}
		if err := lockAccessSession(ctx, tx, actor, access); err != nil {
			return assets.LedgerAnnotation{}, err
		}
		annotation, changed, err := assets.AppendLedgerAnnotation(ctx, tx, uint64(ledger), "operator", actor.ID, request, input.Reason, input.Metadata)
		if err != nil || !changed {
			return annotation, assetError(err)
		}
		return annotation, writeCompletedAudit(ctx, tx, actor.ID, assetLedgerAnnotateAction, character, struct {
			LedgerID     uint64 `json:"ledger_id,string"`
			AnnotationID uint64 `json:"annotation_id,string"`
			Request      string `json:"request_key"`
			Reason       string `json:"reason"`
		}{uint64(ledger), annotation.ID, request, input.Reason})
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, annotation)
	return nil
}
