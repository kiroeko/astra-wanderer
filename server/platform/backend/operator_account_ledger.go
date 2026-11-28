package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type accountAssetChange struct {
	AssetChange
	CharacterID   string `json:"character_id"`
	CharacterName string `json:"character_name"`
}

type accountAssetLedgerPage struct {
	Entries []accountAssetChange `json:"entries"`
	Next    string               `json:"next,omitempty"`
}

func (a *API) operatorAccountLedger(w http.ResponseWriter, r *http.Request, _ Identity) error {
	query, limit, err := keysetPageQuery(r, "from", "until")
	account := r.PathValue("account")
	if err != nil || !ValidKey(account, 64) {
		return ErrInvalid
	}
	from, err := parseOperatorDate(query.Get("from"))
	if err != nil {
		return err
	}
	until, err := parseOperatorDate(query.Get("until"))
	if err != nil || from != nil && until != nil && !from.Before(*until) {
		return ErrInvalid
	}
	scope := strings.Join([]string{account, operatorLedgerDateKey(from), operatorLedgerDateKey(until), ""}, "|")
	after, boundary, err := accountLedgerBoundary(scope, query.Get("after"))
	if err != nil {
		return err
	}
	page, err := a.store.readAccountAssetLedger(r.Context(), account, scope, from, until, after, boundary, limit)
	return Respond(w, page, err)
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
		return nil, 0, ErrInvalid
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	key, matched := strings.CutPrefix(string(data), scope)
	date, id, found := strings.Cut(key, "|")
	at, dateErr := time.Parse(time.RFC3339Nano, date)
	ledgerID, idErr := strconv.ParseInt(id, 10, 64)
	if err != nil || !matched || !found || dateErr != nil || idErr != nil || ledgerID <= 0 ||
		at.UTC().Format(time.RFC3339Nano) != date || !at.Equal(at.Truncate(time.Microsecond)) {
		return nil, 0, ErrInvalid
	}
	return &at, ledgerID, nil
}

func (s *Store) readAccountAssetLedger(ctx context.Context, account, scope string, from, until, after *time.Time,
	boundary int64, limit int,
) (accountAssetLedgerPage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return accountAssetLedgerPage{}, err
	}
	defer tx.Rollback()
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL)`, account).Scan(&exists); err != nil {
		return accountAssetLedgerPage{}, err
	}
	if !exists {
		return accountAssetLedgerPage{}, ErrNotFound
	}
	if from != nil {
		value := operatorDateBound(*from)
		from = &value
	}
	if until != nil {
		value := operatorDateBound(*until)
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
		return accountAssetLedgerPage{}, err
	}
	defer rows.Close()
	page := accountAssetLedgerPage{Entries: make([]accountAssetChange, 0, limit)}
	for rows.Next() {
		if len(page.Entries) == limit {
			last := page.Entries[limit-1]
			key := scope + last.At.UTC().Format(time.RFC3339Nano) + "|" + strconv.FormatUint(last.ID, 10)
			page.Next = base64.RawURLEncoding.EncodeToString([]byte(key))
			break
		}
		var entry accountAssetChange
		if err := scanAssetChange(rows, &entry.AssetChange, &entry.CharacterID, &entry.CharacterName); err != nil {
			return accountAssetLedgerPage{}, err
		}
		page.Entries = append(page.Entries, entry)
	}
	if err := rows.Close(); err != nil {
		return accountAssetLedgerPage{}, err
	}
	if err := rows.Err(); err != nil {
		return accountAssetLedgerPage{}, err
	}
	return page, tx.Commit()
}
