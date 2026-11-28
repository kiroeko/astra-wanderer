package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

type ConfigRelease struct {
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

type configPublish struct {
	Key            string          `json:"key"`
	EffectiveAt    *time.Time      `json:"effective_at"`
	RolloutPercent int             `json:"rollout_percent"`
	SegmentID      string          `json:"segment_id,omitempty"`
	Value          json.RawMessage `json:"value"`
	Reset          bool            `json:"reset,omitempty"`
}

const configColumns = `id::text, config_key, effective_at, rollout_percent, COALESCE(segment_id, ''), format_version, value_data, is_reset`

func scanConfig(row rowScanner, extra ...any) (ConfigRelease, error) {
	var config ConfigRelease
	var value []byte
	fields := []any{&config.ID, &config.Key, &config.EffectiveAt, &config.RolloutPercent, &config.SegmentID, &config.FormatVersion, &value, &config.Reset}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		if IsMissing(err) {
			return ConfigRelease{}, ErrNotFound
		}
		return ConfigRelease{}, err
	}
	if config.FormatVersion != 1 {
		return ConfigRelease{}, ErrInvalid
	}
	config.Value = value
	return config, nil
}

// ReadConfig resolves an account's currently effective release or the
// registered default.
func (s *Store) ReadConfig(ctx context.Context, account, key string) (ConfigRelease, error) {
	return s.resolveConfig(ctx, s.db, account, key, nil)
}

// ReadConfigTx uses the connection already held for a gameplay transaction.
func (s *Store) ReadConfigTx(ctx context.Context, tx *sql.Tx, account, key string) (ConfigRelease, error) {
	if tx == nil {
		return ConfigRelease{}, ErrInvalid
	}
	return s.resolveConfig(ctx, tx, account, key, nil)
}

func (s *Store) resolveConfig(ctx context.Context, query configQueryer, account, key string, at *time.Time) (ConfigRelease, error) {
	if !ValidKey(key, 48) || !ValidKey(account, 64) {
		return ConfigRelease{}, ErrInvalid
	}
	contract, err := s.configContract(ctx, query, key)
	if err != nil {
		return ConfigRelease{}, err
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

type ConfigPage struct {
	Items []ConfigRelease `json:"items"`
	Next  string          `json:"next,omitempty"`
}

const maxConfigPageSize = 32

// ReadConfigPage resolves the declared or previously published keys in order.
// Next is a key cursor, including on pages with few visible values.
func (s *Store) ReadConfigPage(ctx context.Context, account, after string, limit int) (ConfigPage, error) {
	if !ValidKey(account, 64) || (after != "" && !ValidKey(after, 48)) || limit < 1 || limit > maxConfigPageSize {
		return ConfigPage{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ConfigPage{}, err
	}
	defer tx.Rollback()
	var at time.Time
	if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&at); err != nil {
		return ConfigPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT config_key FROM config_contracts
		WHERE config_key > $1 ORDER BY config_key LIMIT $2`, after, limit+1)
	if err != nil {
		return ConfigPage{}, err
	}
	defer rows.Close()
	keys := make([]string, 0, limit+1)
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return ConfigPage{}, err
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return ConfigPage{}, err
	}
	page := ConfigPage{Items: make([]ConfigRelease, 0, len(keys))}
	if len(keys) > limit {
		page.Next = keys[limit-1]
		keys = keys[:limit]
	}
	for _, key := range keys {
		release, err := s.resolveConfig(ctx, tx, account, key, &at)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return ConfigPage{}, err
		}
		page.Items = append(page.Items, release)
	}
	return page, tx.Commit()
}

func (s *Store) configHistory(ctx context.Context) ([]ConfigRelease, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+configColumns+` FROM config_releases
		WHERE config_key NOT LIKE '/runtime/%' ORDER BY id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	releases := make([]ConfigRelease, 0)
	for rows.Next() {
		config, err := scanConfig(rows)
		if err != nil {
			return nil, err
		}
		releases = append(releases, config)
	}
	return releases, rows.Err()
}

func (s *Store) publishConfig(ctx context.Context, operator Identity, request string, input configPublish) (ConfigRelease, error) {
	if !ValidKey(input.Key, 48) || input.Reset {
		return ConfigRelease{}, ErrInvalid
	}
	return s.writeConfigRelease(ctx, operator, request, input, "publish_config")
}

func (s *Store) resetConfig(ctx context.Context, operator Identity, request, key string) (ConfigRelease, error) {
	if !ValidKey(key, 48) {
		return ConfigRelease{}, ErrInvalid
	}
	return s.writeConfigRelease(ctx, operator, request, configPublish{Key: key, RolloutPercent: 100, Reset: true}, "reset_config")
}

func (s *Store) writeConfigRelease(ctx context.Context, operator Identity, request string, input configPublish, auditAction string) (ConfigRelease, error) {
	if !ValidKey(request, 96) || (!input.Reset && !validSave(input.Value)) || input.RolloutPercent < 1 || input.RolloutPercent > 100 ||
		(input.SegmentID != "" && (auditAction != "publish_config" || input.Reset)) {
		return ConfigRelease{}, ErrInvalid
	}
	if input.EffectiveAt != nil {
		if input.EffectiveAt.Year() < 1000 || input.EffectiveAt.Year() > 9999 {
			return ConfigRelease{}, ErrInvalid
		}
		utc := input.EffectiveAt.UTC().Truncate(time.Microsecond)
		input.EffectiveAt = &utc
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return ConfigRelease{}, err
	}
	digest := sha256.Sum256(encoded)
	return InTx(ctx, s, func(tx *sql.Tx) (ConfigRelease, error) {
		if err := lockAccounts(ctx, tx, operator.ID); err != nil {
			return ConfigRelease{}, err
		}
		var role Role
		if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1`, operator.ID).Scan(&role); err != nil {
			return ConfigRelease{}, err
		}
		if roleLevel(role) < roleLevel(Operator) {
			return ConfigRelease{}, ErrForbidden
		}
		var previousDigest []byte
		previous, err := scanConfig(tx.QueryRowContext(ctx, `SELECT `+configColumns+`, request_hash FROM config_releases
			WHERE operator_id = $1 AND request_id = $2`, operator.ID, request), &previousDigest)
		if err == nil {
			if !bytes.Equal(digest[:], previousDigest) {
				return ConfigRelease{}, ErrConflict
			}
			return previous, nil
		}
		if err != ErrNotFound {
			return ConfigRelease{}, err
		}
		if auditAction == "publish_config" {
			if input.SegmentID != "" && !s.segmentKnown(input.SegmentID) {
				return ConfigRelease{}, fmt.Errorf("%w: unknown config audience %q", ErrInvalid, input.SegmentID)
			}
			// Coordinate validation with a developer registering a previously
			// free-form key on another host.
			if err := ensureConfigContract(ctx, tx, input.Key); err != nil {
				return ConfigRelease{}, err
			}
			contract, err := s.configContract(ctx, tx, input.Key)
			if err != nil {
				return ConfigRelease{}, err
			}
			if contract != nil {
				if err := contract.validate(input.Value); err != nil {
					return ConfigRelease{}, fmt.Errorf("%w: config %q: %v", ErrInvalid, input.Key, err)
				}
				// Validate the representation the database will store.
				var stored []byte
				if err := tx.QueryRowContext(ctx, `SELECT $1::jsonb`, string(input.Value)).Scan(&stored); err != nil {
					if state := SQLState(err); state == "22P02" || state == "22P05" || state == "22003" {
						return ConfigRelease{}, fmt.Errorf("%w: config %q cannot be stored as JSON", ErrInvalid, input.Key)
					}
					return ConfigRelease{}, err
				}
				if err := contract.validate(stored); err != nil {
					return ConfigRelease{}, fmt.Errorf("%w: stored config %q: %v", ErrInvalid, input.Key, err)
				}
			}
		}
		var value any = []byte(input.Value)
		if input.Reset {
			var key string
			err := tx.QueryRowContext(ctx, `SELECT config_key FROM config_contracts WHERE config_key = $1 FOR UPDATE`, input.Key).Scan(&key)
			if IsMissing(err) {
				return ConfigRelease{}, ErrNotFound
			}
			if err != nil {
				return ConfigRelease{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE config_releases SET notice_pending = FALSE
				WHERE config_key = $1 AND notice_pending = TRUE`, key); err != nil {
				return ConfigRelease{}, err
			}
			value = nil
		}
		release, err := scanConfig(tx.QueryRowContext(ctx, `INSERT INTO config_releases
			(config_key, operator_id, request_id, request_hash, effective_at, rollout_percent, format_version, value_data,
			 is_reset, notice_pending, segment_id)
			VALUES ($1, $2, $3, $4, COALESCE($5::timestamptz, statement_timestamp()), $6, 1, $7::jsonb, $8,
			 COALESCE($5 > statement_timestamp(), FALSE), NULLIF($9, ''))
			RETURNING `+configColumns,
			input.Key, operator.ID, request, digest[:], input.EffectiveAt, input.RolloutPercent, value, input.Reset, input.SegmentID))
		if err != nil {
			if state := SQLState(err); state == "22P02" || state == "22P05" || state == "22003" {
				return ConfigRelease{}, fmt.Errorf("%w: config %q cannot be stored as JSON", ErrInvalid, input.Key)
			}
			return ConfigRelease{}, err
		}
		if ValidKey(input.Key, 48) {
			if err := markLive(ctx, tx, configTopic(input.Key)); err != nil {
				return ConfigRelease{}, err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
			VALUES ($1, $2, $3, 'success', jsonb_strip_nulls(jsonb_build_object('id', $4::text, 'rollout_percent', $5::integer,
			'segment_id', NULLIF($6::text, ''))), statement_timestamp())`,
			operator.ID, auditAction, release.Key, release.ID, release.RolloutPercent, release.SegmentID)
		return release, err
	})
}

func (a *API) registerConfigRoutes() {
	a.registerRuntimeSettings()
	a.Protect("GET /v1/configs", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		limit := maxConfigPageSize
		if value := r.URL.Query().Get("limit"); value != "" {
			var err error
			limit, err = strconv.Atoi(value)
			if err != nil {
				return ErrInvalid
			}
		}
		page, err := a.store.ReadConfigPage(r.Context(), user.ID, r.URL.Query().Get("after"), limit)
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/configs/{key}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		release, err := a.store.ReadConfig(r.Context(), user.ID, r.PathValue("key"))
		return Respond(w, release, err)
	})
	a.operator("GET /v1/admin/configs", "configs.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		releases, err := a.store.configHistory(r.Context())
		return Respond(w, releases, err)
	})
	a.operator("GET /v1/admin/config-definitions", "configs.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		definitions, err := a.store.configDefinitions(r.Context())
		return Respond(w, definitions, err)
	})
	a.operator("POST /v1/admin/configs", "configs.write", func(w http.ResponseWriter, r *http.Request, operator Identity) error {
		var input configPublish
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		release, err := a.store.publishConfig(r.Context(), operator, r.Header.Get("Idempotency-Key"), input)
		return Respond(w, release, err)
	})
	a.operator("DELETE /v1/admin/configs/{key}", "configs.write", func(w http.ResponseWriter, r *http.Request, operator Identity) error {
		release, err := a.store.resetConfig(r.Context(), operator, r.Header.Get("Idempotency-Key"), r.PathValue("key"))
		return Respond(w, release, err)
	})
}
