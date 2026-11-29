package configs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type Release struct {
	ID             string          `json:"id"`
	Key            string          `json:"key"`
	EffectiveAt    time.Time       `json:"effective_at"`
	RolloutPercent int             `json:"rollout_percent"`
	SegmentID      string          `json:"segment_id,omitempty"`
	FormatVersion  uint32          `json:"format_version"`
	Value          json.RawMessage `json:"value"`
	Default        bool            `json:"default,omitempty"`
	Reset          bool            `json:"reset,omitempty"`
}

type Publication struct {
	Key            string          `json:"key"`
	EffectiveAt    *time.Time      `json:"effective_at"`
	RolloutPercent int             `json:"rollout_percent"`
	SegmentID      string          `json:"segment_id,omitempty"`
	Value          json.RawMessage `json:"value"`
	Reset          bool            `json:"reset,omitempty"`
}

const configColumns = `id::text, config_key, effective_at, rollout_percent, COALESCE(segment_id, ''), format_version, value_data, is_reset`

func scanConfig(row rowScanner, extra ...any) (Release, error) {
	var config Release
	var value []byte
	fields := []any{&config.ID, &config.Key, &config.EffectiveAt, &config.RolloutPercent, &config.SegmentID, &config.FormatVersion, &value, &config.Reset}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		if isMissing(err) {
			return Release{}, ErrNotFound
		}
		return Release{}, err
	}
	if config.FormatVersion != 1 {
		return Release{}, ErrInvalid
	}
	config.Value = value
	return config, nil
}

// Read resolves an account's currently effective release or the
// registered default.
func (s *Repository) Read(ctx context.Context, account, key string) (Release, error) {
	return s.resolveConfig(ctx, s.db, account, key, nil)
}

// ReadTx uses the connection already held for a gameplay transaction.
func (s *Repository) ReadTx(ctx context.Context, tx *sql.Tx, account, key string) (Release, error) {
	if tx == nil {
		return Release{}, ErrInvalid
	}
	return s.resolveConfig(ctx, tx, account, key, nil)
}

func (s *Repository) resolveConfig(ctx context.Context, query configQueryer, account, key string, at *time.Time) (Release, error) {
	if !keys.Valid(key, 48) || !keys.Valid(account, 64) {
		return Release{}, ErrInvalid
	}
	contract, err := s.configContract(ctx, query, key)
	if err != nil {
		return Release{}, err
	}
	sum := sha256.Sum256([]byte(key + ":" + account))
	bucket := binary.BigEndian.Uint64(sum[:8]) % 100
	release, err := scanConfig(query.QueryRowContext(ctx, `SELECT `+configColumns+` FROM config_releases
		WHERE config_key = $1 AND effective_at <= COALESCE($2::timestamptz, statement_timestamp())
		AND rollout_percent > $3 AND is_reset = FALSE
		AND id > COALESCE((SELECT MAX(id) FROM config_releases WHERE config_key = $1 AND is_reset = TRUE), 0)
		AND (`+s.segmentConfigFilter()+`)
		ORDER BY effective_at DESC, id DESC LIMIT 1`, key, at, int(bucket), account))
	// Audience keys belong to release management, including when this result
	// is forwarded through the configuration stream or a gameplay transaction.
	release.SegmentID = ""
	if contract == nil || (err != nil && !errors.Is(err, ErrNotFound)) {
		return release, err
	}
	if err == nil && contract.validate(release.Value) == nil {
		return release, nil
	}
	return contract.defaultRelease()
}

type Page struct {
	Items []Release `json:"items"`
	Next  string    `json:"next,omitempty"`
}

const MaxPageSize = 32

// List resolves the declared or previously published keys in order.
// Next is a key cursor, including on pages with few visible values.
func (s *Repository) List(ctx context.Context, account, after string, limit int) (Page, error) {
	if !keys.Valid(account, 64) || (after != "" && !keys.Valid(after, 48)) || limit < 1 || limit > MaxPageSize {
		return Page{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback()
	var at time.Time
	if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&at); err != nil {
		return Page{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT config_key FROM config_contracts
		WHERE config_key > $1 ORDER BY config_key LIMIT $2`, after, limit+1)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	pageKeys := make([]string, 0, limit+1)
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return Page{}, err
		}
		pageKeys = append(pageKeys, key)
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	page := Page{Items: make([]Release, 0, len(pageKeys))}
	if len(pageKeys) > limit {
		page.Next = pageKeys[limit-1]
		pageKeys = pageKeys[:limit]
	}
	for _, key := range pageKeys {
		release, err := s.resolveConfig(ctx, tx, account, key, &at)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return Page{}, err
		}
		page.Items = append(page.Items, release)
	}
	return page, tx.Commit()
}

func (s *Repository) History(ctx context.Context) ([]Release, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+configColumns+` FROM config_releases
		WHERE config_key NOT LIKE '/runtime/%' ORDER BY id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	releases := make([]Release, 0)
	for rows.Next() {
		config, err := scanConfig(rows)
		if err != nil {
			return nil, err
		}
		releases = append(releases, config)
	}
	return releases, rows.Err()
}

// PublishTx records a gameplay configuration and its request receipt. The
// caller locks the writer account, verifies authorization and writes audit.
func (s *Repository) PublishTx(ctx context.Context, tx *sql.Tx, operator, request string, input Publication) (Release, bool, error) {
	if !keys.Valid(input.Key, 48) || input.Reset {
		return Release{}, false, ErrInvalid
	}
	return s.writeRelease(ctx, tx, operator, request, input, false)
}

// ResetTx suppresses earlier releases under the caller's writer account lock.
func (s *Repository) ResetTx(ctx context.Context, tx *sql.Tx, operator, request, key string) (Release, bool, error) {
	if !keys.Valid(key, 48) {
		return Release{}, false, ErrInvalid
	}
	return s.writeRelease(ctx, tx, operator, request, Publication{Key: key, RolloutPercent: 100, Reset: true}, false)
}

func (s *Repository) writeRelease(ctx context.Context, tx *sql.Tx, operator, request string, input Publication, runtime bool) (Release, bool, error) {
	if !keys.Valid(request, 96) || (!input.Reset && !validObject(input.Value)) || input.RolloutPercent < 1 || input.RolloutPercent > 100 ||
		(input.SegmentID != "" && (runtime || input.Reset)) {
		return Release{}, false, ErrInvalid
	}
	if input.EffectiveAt != nil {
		if input.EffectiveAt.Year() < 1000 || input.EffectiveAt.Year() > 9999 {
			return Release{}, false, ErrInvalid
		}
		utc := input.EffectiveAt.UTC().Truncate(time.Microsecond)
		input.EffectiveAt = &utc
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return Release{}, false, err
	}
	digest := sha256.Sum256(encoded)
	var previousDigest []byte
	previous, err := scanConfig(tx.QueryRowContext(ctx, `SELECT `+configColumns+`, request_hash FROM config_releases
		WHERE operator_id = $1 AND request_id = $2`, operator, request), &previousDigest)
	if err == nil {
		if !bytes.Equal(digest[:], previousDigest) {
			return Release{}, false, ErrConflict
		}
		return previous, false, nil
	}
	if err != ErrNotFound {
		return Release{}, false, err
	}
	if !runtime && !input.Reset {
		if input.SegmentID != "" && !s.segmentKnown(input.SegmentID) {
			return Release{}, false, fmt.Errorf("%w: unknown config audience %q", ErrInvalid, input.SegmentID)
		}
		// Coordinate validation with a developer registering a previously
		// free-form key on another host.
		if err := ensureConfigContract(ctx, tx, input.Key); err != nil {
			return Release{}, false, err
		}
		contract, err := s.configContract(ctx, tx, input.Key)
		if err != nil {
			return Release{}, false, err
		}
		if contract != nil {
			if err := contract.validate(input.Value); err != nil {
				return Release{}, false, fmt.Errorf("%w: config %q: %v", ErrInvalid, input.Key, err)
			}
			// Validate the representation the database will store.
			var stored []byte
			if err := tx.QueryRowContext(ctx, `SELECT $1::jsonb`, string(input.Value)).Scan(&stored); err != nil {
				if state := sqlState(err); state == "22P02" || state == "22P05" || state == "22003" {
					return Release{}, false, fmt.Errorf("%w: config %q cannot be stored as JSON", ErrInvalid, input.Key)
				}
				return Release{}, false, err
			}
			if err := contract.validate(stored); err != nil {
				return Release{}, false, fmt.Errorf("%w: stored config %q: %v", ErrInvalid, input.Key, err)
			}
		}
	}
	var value any = []byte(input.Value)
	if input.Reset {
		var key string
		err := tx.QueryRowContext(ctx, `SELECT config_key FROM config_contracts WHERE config_key = $1 FOR UPDATE`, input.Key).Scan(&key)
		if isMissing(err) {
			return Release{}, false, ErrNotFound
		}
		if err != nil {
			return Release{}, false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE config_releases SET notice_pending = FALSE
			WHERE config_key = $1 AND notice_pending = TRUE`, key); err != nil {
			return Release{}, false, err
		}
		value = nil
	}
	release, err := scanConfig(tx.QueryRowContext(ctx, `INSERT INTO config_releases
		(config_key, operator_id, request_id, request_hash, effective_at, rollout_percent, format_version, value_data,
		 is_reset, notice_pending, segment_id)
		VALUES ($1, $2, $3, $4, COALESCE($5::timestamptz, statement_timestamp()), $6, 1, $7::jsonb, $8,
		 COALESCE($5 > statement_timestamp(), FALSE), NULLIF($9, ''))
		RETURNING `+configColumns,
		input.Key, operator, request, digest[:], input.EffectiveAt, input.RolloutPercent, value, input.Reset, input.SegmentID))
	if err != nil {
		if state := sqlState(err); state == "22P02" || state == "22P05" || state == "22003" {
			return Release{}, false, fmt.Errorf("%w: config %q cannot be stored as JSON", ErrInvalid, input.Key)
		}
		return Release{}, false, err
	}
	if !runtime {
		if err := s.notify(ctx, tx, input.Key); err != nil {
			return Release{}, false, err
		}
	}

	return release, true, nil
}
