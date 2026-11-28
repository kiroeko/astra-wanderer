package backend

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	assetLedgerAnnotatePermission = "characters.ledger.annotate"
	assetLedgerAnnotateAction     = "append_asset_ledger_annotation"
)

type AssetLedgerAnnotation struct {
	ID         uint64          `json:"id,string"`
	LedgerID   uint64          `json:"ledger_id,string"`
	AuthorKind string          `json:"author_kind"`
	AuthorKey  string          `json:"author_key"`
	Metadata   json.RawMessage `json:"metadata"`
	CreatedAt  time.Time       `json:"created_at"`
}

type AssetLedgerAnnotationPage struct {
	Annotations []AssetLedgerAnnotation `json:"annotations"`
	Next        string                  `json:"next,omitempty"`
}

const ledgerAnnotationColumns = "id, ledger_id, author_kind, author_key, metadata, created_at"

func scanLedgerAnnotation(row rowScanner, extra ...any) (AssetLedgerAnnotation, error) {
	var annotation AssetLedgerAnnotation
	dest := []any{&annotation.ID, &annotation.LedgerID, &annotation.AuthorKind, &annotation.AuthorKey, &annotation.Metadata, &annotation.CreatedAt}
	err := row.Scan(append(dest, extra...)...)
	return annotation, err
}

// AppendAssetLedgerAnnotation records trusted metadata against a committed
// transaction. Retries use the same character, entry, source and request key.
func (s *Store) AppendAssetLedgerAnnotation(ctx context.Context, character string, ledgerID uint64, source, request string,
	metadata json.RawMessage,
) (AssetLedgerAnnotation, error) {
	if !validLedgerAnnotationTarget(character, ledgerID) || !ValidKey(source, 64) || !ValidKey(request, 96) ||
		!validLedgerAnnotationMetadata(metadata) {
		return AssetLedgerAnnotation{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (AssetLedgerAnnotation, error) {
		owner, err := ledgerAnnotationOwner(ctx, tx, character, ledgerID)
		if err != nil {
			return AssetLedgerAnnotation{}, err
		}
		if err := lockAccounts(ctx, tx, owner); err != nil {
			return AssetLedgerAnnotation{}, err
		}
		annotation, _, err := appendLedgerAnnotation(ctx, tx, ledgerID, "runtime", source, request, "", metadata)
		return annotation, err
	})
}

// AssetLedgerAnnotations lists notes on one committed transaction, newest first.
func (s *Store) AssetLedgerAnnotations(ctx context.Context, character string, ledgerID uint64, after string, limit int) (AssetLedgerAnnotationPage, error) {
	return s.readAssetLedgerAnnotations(ctx, Identity{}, character, ledgerID, after, limit)
}

func (s *Store) readAssetLedgerAnnotations(ctx context.Context, actor Identity, character string, ledgerID uint64, after string,
	limit int,
) (AssetLedgerAnnotationPage, error) {
	if !validLedgerAnnotationTarget(character, ledgerID) || limit < 1 || limit > 100 {
		return AssetLedgerAnnotationPage{}, ErrInvalid
	}
	scope := "ledger-annotations:" + character + ":" + strconv.FormatUint(ledgerID, 10)
	cursor, err := parseKeysetCursor(scope, after)
	if err != nil {
		return AssetLedgerAnnotationPage{}, err
	}
	var before sql.NullInt64
	if cursor != "" {
		before.Int64, err = parseLedgerAnnotationID(cursor)
		if err != nil {
			return AssetLedgerAnnotationPage{}, err
		}
		before.Valid = true
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return AssetLedgerAnnotationPage{}, err
	}
	defer tx.Rollback()
	if actor.ID != "" {
		if err := requireOperatorPermissions(ctx, tx, actor, "characters.read"); err != nil {
			return AssetLedgerAnnotationPage{}, err
		}
	}
	if _, err := ledgerAnnotationOwner(ctx, tx, character, ledgerID); err != nil {
		return AssetLedgerAnnotationPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+ledgerAnnotationColumns+` FROM asset_ledger_annotations
		WHERE ledger_id = $1 AND ($2::bigint IS NULL OR id < $2) ORDER BY id DESC LIMIT $3`, int64(ledgerID), before, limit+1)
	if err != nil {
		return AssetLedgerAnnotationPage{}, err
	}
	defer rows.Close()
	page := AssetLedgerAnnotationPage{Annotations: make([]AssetLedgerAnnotation, 0, limit)}
	for rows.Next() {
		annotation, err := scanLedgerAnnotation(rows)
		if err != nil {
			return AssetLedgerAnnotationPage{}, err
		}
		if len(page.Annotations) == limit {
			last := page.Annotations[limit-1].ID
			page.Next = keysetCursor(scope, strconv.FormatUint(last, 10))
			break
		}
		page.Annotations = append(page.Annotations, annotation)
	}
	if err := rows.Close(); err != nil {
		return AssetLedgerAnnotationPage{}, err
	}
	if err := rows.Err(); err != nil {
		return AssetLedgerAnnotationPage{}, err
	}
	return page, tx.Commit()
}

func validLedgerAnnotationTarget(character string, ledgerID uint64) bool {
	return ValidKey(character, 64) && ledgerID > 0 && ledgerID <= math.MaxInt64
}

func parseLedgerAnnotationID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return 0, ErrInvalid
	}
	return id, nil
}

func validLedgerAnnotationMetadata(metadata json.RawMessage) bool {
	if len(metadata) > 4096 || !utf8.Valid(metadata) {
		return false
	}
	return bytes.HasPrefix(bytes.TrimSpace(metadata), []byte("{")) && json.Valid(metadata) && validJSONDepth(metadata, 16)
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

func appendLedgerAnnotation(ctx context.Context, tx *sql.Tx, ledgerID uint64, kind, author, request, reason string,
	metadata json.RawMessage,
) (AssetLedgerAnnotation, bool, error) {
	args := []any{int64(ledgerID), kind, author, request, string(metadata), reason}
	annotation, err := scanLedgerAnnotation(tx.QueryRowContext(ctx, `INSERT INTO asset_ledger_annotations
		(ledger_id, author_kind, author_key, request_key, metadata, reason)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6)
		ON CONFLICT (ledger_id, author_kind, author_key, request_key) DO NOTHING RETURNING `+ledgerAnnotationColumns, args...))
	if !IsMissing(err) {
		var databaseError *pgconn.PgError
		if errors.As(err, &databaseError) && (databaseError.Code == "22P05" || databaseError.Code == "22003" ||
			databaseError.ConstraintName == "asset_ledger_annotation_metadata") {
			return AssetLedgerAnnotation{}, false, ErrInvalid
		}
		return annotation, err == nil, err
	}
	var unchanged bool
	prior, err := scanLedgerAnnotation(tx.QueryRowContext(ctx, `SELECT `+ledgerAnnotationColumns+`, metadata = $5::jsonb AND reason = $6
		FROM asset_ledger_annotations WHERE ledger_id = $1 AND author_kind = $2 AND author_key = $3 AND request_key = $4`, args...), &unchanged)
	if err == nil && !unchanged {
		return AssetLedgerAnnotation{}, false, ErrConflict
	}
	return prior, false, err
}

func (a *API) registerLedgerAnnotationRoutes() {
	const path = "/v1/admin/characters/{character}/ledger/{ledger}/annotations"
	a.operator("GET "+path, "characters.read", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		query, limit, err := keysetPageQuery(r)
		if err != nil {
			return err
		}
		ledger, err := parseLedgerAnnotationID(r.PathValue("ledger"))
		if err != nil {
			return err
		}
		page, err := a.store.readAssetLedgerAnnotations(r.Context(), actor, r.PathValue("character"), uint64(ledger), query.Get("after"), limit)
		return Respond(w, page, err)
	})
	a.operator("POST "+path, assetLedgerAnnotatePermission, a.operatorAppendLedgerAnnotation)
}

func (a *API) operatorAppendLedgerAnnotation(w http.ResponseWriter, r *http.Request, actor Identity) error {
	ledger, err := parseLedgerAnnotationID(r.PathValue("ledger"))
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
	if !validOperatorReason(input.Reason) || !validLedgerAnnotationMetadata(input.Metadata) {
		return ErrInvalid
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	access, ok := tokenHash(token)
	if !ok {
		return ErrUnauthorized
	}
	ctx := r.Context()
	annotation, err := InTx(ctx, a.store, func(tx *sql.Tx) (AssetLedgerAnnotation, error) {
		if err := requireOperatorPermissions(ctx, tx, actor, "characters.read"); err != nil {
			return AssetLedgerAnnotation{}, err
		}
		owner, err := ledgerAnnotationOwner(ctx, tx, character, uint64(ledger))
		if err != nil {
			return AssetLedgerAnnotation{}, err
		}
		pair := orderedPair(owner, actor.ID)
		if err := lockAccounts(ctx, tx, pair.first, pair.second); err != nil {
			return AssetLedgerAnnotation{}, err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, "characters.read", assetLedgerAnnotatePermission); err != nil {
			return AssetLedgerAnnotation{}, err
		}
		if err := lockAccessSession(ctx, tx, actor, access); err != nil {
			return AssetLedgerAnnotation{}, err
		}
		annotation, changed, err := appendLedgerAnnotation(ctx, tx, uint64(ledger), "operator", actor.ID, request, input.Reason, input.Metadata)
		if err != nil || !changed {
			return annotation, err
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
