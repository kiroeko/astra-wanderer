package economy

import (
	"context"
	"database/sql"
	"encoding/base64"
	"strconv"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type AccountAssetChange struct {
	AssetChange
	CharacterID   string `json:"character_id"`
	CharacterName string `json:"character_name"`
}

type AccountLedgerPage struct {
	Entries []AccountAssetChange `json:"entries"`
	Next    string               `json:"next,omitempty"`
}

func (s *Administration) AccountLedger(ctx context.Context, account string, from, until *time.Time, cursor string, limit int) (AccountLedgerPage, error) {
	if !keys.Valid(account, 64) || from != nil && until != nil && !from.Before(*until) || limit < 1 || limit > 100 {
		return AccountLedgerPage{}, postgres.ErrInvalid
	}
	scope := strings.Join([]string{account, operatorLedgerDateKey(from), operatorLedgerDateKey(until), ""}, "|")
	after, boundary, err := accountLedgerBoundary(scope, cursor)
	if err != nil {
		return AccountLedgerPage{}, err
	}
	return s.readAccountAssetLedger(ctx, account, scope, from, until, after, boundary, limit)
}

func operatorLedgerDateKey(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.Format(time.RFC3339Nano)
}

func accountLedgerBoundary(scope, cursor string) (*time.Time, int64, error) {
	if cursor == "" {
		return nil, 0, nil
	}
	if len(cursor) > 300 {
		return nil, 0, postgres.ErrInvalid
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	key, matched := strings.CutPrefix(string(data), scope)
	date, id, found := strings.Cut(key, "|")
	at, dateErr := time.Parse(time.RFC3339Nano, date)
	ledgerID, idErr := strconv.ParseInt(id, 10, 64)
	if err != nil || !matched || !found || dateErr != nil || idErr != nil || ledgerID <= 0 ||
		at.UTC().Format(time.RFC3339Nano) != date || !at.Equal(at.Truncate(time.Microsecond)) {
		return nil, 0, postgres.ErrInvalid
	}
	return &at, ledgerID, nil
}

func (s *Administration) readAccountAssetLedger(ctx context.Context, account, scope string, from, until, after *time.Time,
	boundary int64, limit int,
) (AccountLedgerPage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return AccountLedgerPage{}, err
	}
	defer tx.Rollback()
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL)`, account).Scan(&exists); err != nil {
		return AccountLedgerPage{}, err
	}
	if !exists {
		return AccountLedgerPage{}, postgres.ErrNotFound
	}
	if from != nil {
		value := postgres.CeilMicrosecond(*from)
		from = &value
	}
	if until != nil {
		value := postgres.CeilMicrosecond(*until)
		until = &value
	}
	// Fetch at most one candidate page per character, using the character/time index.
	// The outer merge bounds work before resolving receipt and currency details.
	rows, err := tx.QueryContext(ctx, `WITH page AS (
		SELECT c.id AS character_id, c.name, x.* FROM characters c
		CROSS JOIN LATERAL (SELECT l.id, l.source, l.receipt_id, l.item_key, l.item_delta, l.created_at FROM asset_ledger l
			WHERE l.character_id = c.id AND ($2::timestamptz IS NULL OR l.created_at >= $2)
			AND ($3::timestamptz IS NULL OR l.created_at < $3)
			AND ($4::timestamptz IS NULL OR (l.created_at, l.id) < ($4, $5))
			ORDER BY l.created_at DESC, l.id DESC LIMIT $6) x
		WHERE c.account_id = $1 ORDER BY x.created_at DESC, x.id DESC LIMIT $6
	) SELECT l.character_id, l.name, `+assetChangeProjection+`
	FROM page l LEFT JOIN operator_grants g ON l.source = 'grant' AND g.id = l.receipt_id
	ORDER BY l.created_at DESC, l.id DESC`, account, from, until, after, boundary, limit+1)
	if err != nil {
		return AccountLedgerPage{}, err
	}
	defer rows.Close()
	page := AccountLedgerPage{Entries: make([]AccountAssetChange, 0, limit)}
	for rows.Next() {
		if len(page.Entries) == limit {
			last := page.Entries[limit-1]
			key := scope + last.At.UTC().Format(time.RFC3339Nano) + "|" + strconv.FormatUint(last.ID, 10)
			page.Next = base64.RawURLEncoding.EncodeToString([]byte(key))
			break
		}
		var entry AccountAssetChange
		if err := scanAssetChange(rows, &entry.AssetChange, &entry.CharacterID, &entry.CharacterName); err != nil {
			return AccountLedgerPage{}, err
		}
		page.Entries = append(page.Entries, entry)
	}
	if err := rows.Close(); err != nil {
		return AccountLedgerPage{}, err
	}
	if err := rows.Err(); err != nil {
		return AccountLedgerPage{}, err
	}
	return page, tx.Commit()
}
