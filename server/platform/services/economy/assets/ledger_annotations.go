package assets

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/kiroeko/astra-wanderer/server/platform/core/jsondoc"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

var ErrInvalidAnnotation = errors.New("invalid ledger annotation")

type LedgerAnnotation struct {
	ID         uint64          `json:"id,string"`
	LedgerID   uint64          `json:"ledger_id,string"`
	AuthorKind string          `json:"author_kind"`
	AuthorKey  string          `json:"author_key"`
	Metadata   json.RawMessage `json:"metadata"`
	CreatedAt  time.Time       `json:"created_at"`
}

type LedgerAnnotationPage struct {
	Annotations []LedgerAnnotation `json:"annotations"`
	Next        string             `json:"next,omitempty"`
}

const ledgerAnnotationColumns = "id, ledger_id, author_kind, author_key, metadata, created_at"

func scanLedgerAnnotation(row interface{ Scan(...any) error }, extra ...any) (LedgerAnnotation, error) {
	var annotation LedgerAnnotation
	dest := []any{&annotation.ID, &annotation.LedgerID, &annotation.AuthorKind, &annotation.AuthorKey, &annotation.Metadata, &annotation.CreatedAt}
	err := row.Scan(append(dest, extra...)...)
	return annotation, err
}

// LedgerAnnotationSelection is one scoped page of a character's ledger entry.
type LedgerAnnotationSelection struct {
	ledgerID uint64
	scope    string
	before   sql.NullInt64
	limit    int
}

func PrepareLedgerAnnotations(character string, ledgerID uint64, after string, limit int) (LedgerAnnotationSelection, error) {
	if !ValidAnnotationTarget(character, ledgerID) || limit < 1 || limit > 100 {
		return LedgerAnnotationSelection{}, ErrInvalidAnnotation
	}
	scope := "ledger-annotations:" + character + ":" + strconv.FormatUint(ledgerID, 10)
	cursor, ok := keys.DecodeCursor(scope, after, 64)
	if !ok {
		return LedgerAnnotationSelection{}, ErrInvalidAnnotation
	}
	var before sql.NullInt64
	if cursor != "" {
		id, err := ParseAnnotationID(cursor)
		if err != nil {
			return LedgerAnnotationSelection{}, err
		}
		before = sql.NullInt64{Int64: id, Valid: true}
	}
	return LedgerAnnotationSelection{ledgerID: ledgerID, scope: scope, before: before, limit: limit}, nil
}

// Read returns a page in the caller's already-authorized transaction.
func (selection LedgerAnnotationSelection) Read(ctx context.Context, tx *sql.Tx) (LedgerAnnotationPage, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+ledgerAnnotationColumns+` FROM asset_ledger_annotations
		WHERE ledger_id = $1 AND ($2::bigint IS NULL OR id < $2) ORDER BY id DESC LIMIT $3`, int64(selection.ledgerID), selection.before, selection.limit+1)
	if err != nil {
		return LedgerAnnotationPage{}, err
	}
	defer rows.Close()
	page := LedgerAnnotationPage{Annotations: make([]LedgerAnnotation, 0, selection.limit)}
	for rows.Next() {
		annotation, err := scanLedgerAnnotation(rows)
		if err != nil {
			return LedgerAnnotationPage{}, err
		}
		if len(page.Annotations) == selection.limit {
			last := page.Annotations[selection.limit-1].ID
			page.Next = keys.EncodeCursor(selection.scope, strconv.FormatUint(last, 10))
			break
		}
		page.Annotations = append(page.Annotations, annotation)
	}
	if err := rows.Close(); err != nil {
		return LedgerAnnotationPage{}, err
	}
	if err := rows.Err(); err != nil {
		return LedgerAnnotationPage{}, err
	}
	return page, nil
}

func ValidAnnotationTarget(character string, ledgerID uint64) bool {
	return keys.Valid(character, 64) && ledgerID > 0 && ledgerID <= math.MaxInt64
}

func ParseAnnotationID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return 0, ErrInvalidAnnotation
	}
	return id, nil
}

func ValidAnnotationMetadata(metadata json.RawMessage) bool {
	if len(metadata) > 4096 || !utf8.Valid(metadata) {
		return false
	}
	return bytes.HasPrefix(bytes.TrimSpace(metadata), []byte("{")) && json.Valid(metadata) && jsondoc.ValidDepth(metadata, 16)
}

// AppendLedgerAnnotation writes an annotation or returns its original receipt.
// The caller authorizes access to the ledger entry and audits when created.
func AppendLedgerAnnotation(ctx context.Context, tx *sql.Tx, ledgerID uint64, kind, author, request, reason string,
	metadata json.RawMessage,
) (LedgerAnnotation, bool, error) {
	args := []any{int64(ledgerID), kind, author, request, string(metadata), reason}
	annotation, err := scanLedgerAnnotation(tx.QueryRowContext(ctx, `INSERT INTO asset_ledger_annotations
		(ledger_id, author_kind, author_key, request_key, metadata, reason)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6)
		ON CONFLICT (ledger_id, author_kind, author_key, request_key) DO NOTHING RETURNING `+ledgerAnnotationColumns, args...))
	if !errors.Is(err, sql.ErrNoRows) {
		var databaseError *pgconn.PgError
		if errors.As(err, &databaseError) && (databaseError.Code == "22P05" || databaseError.Code == "22003" ||
			databaseError.ConstraintName == "asset_ledger_annotation_metadata") {
			return LedgerAnnotation{}, false, ErrInvalidAnnotation
		}
		return annotation, err == nil, err
	}
	var unchanged bool
	prior, err := scanLedgerAnnotation(tx.QueryRowContext(ctx, `SELECT `+ledgerAnnotationColumns+`, metadata = $5::jsonb AND reason = $6
		FROM asset_ledger_annotations WHERE ledger_id = $1 AND author_kind = $2 AND author_key = $3 AND request_key = $4`, args...), &unchanged)
	if err == nil && !unchanged {
		return LedgerAnnotation{}, false, ErrReceiptConflict
	}
	return prior, false, err
}
