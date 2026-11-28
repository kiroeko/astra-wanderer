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
	"time"
)

type ConfigRelease struct {
	ID             string          `json:"id"`
	Key            string          `json:"key"`
	EffectiveAt    time.Time       `json:"effective_at"`
	RolloutPercent int             `json:"rollout_percent"`
	FormatVersion  uint32          `json:"format_version"`
	Value          json.RawMessage `json:"value"`
	Default        bool            `json:"default,omitempty"`
}

type configPublish struct {
	Key            string          `json:"key"`
	EffectiveAt    *time.Time      `json:"effective_at"`
	RolloutPercent int             `json:"rollout_percent"`
	Value          json.RawMessage `json:"value"`
}

const configColumns = `CAST(id AS CHAR), config_key, effective_at, rollout_percent, format_version, value_data`

func scanConfig(row rowScanner, extra ...any) (ConfigRelease, error) {
	var config ConfigRelease
	var value []byte
	fields := []any{&config.ID, &config.Key, &config.EffectiveAt, &config.RolloutPercent, &config.FormatVersion, &value}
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
	return s.resolveConfig(ctx, s.db, account, key)
}

// ReadConfigTx uses the connection already held for a gameplay transaction.
func (s *Store) ReadConfigTx(ctx context.Context, tx *sql.Tx, account, key string) (ConfigRelease, error) {
	if tx == nil {
		return ConfigRelease{}, ErrInvalid
	}
	return s.resolveConfig(ctx, tx, account, key)
}

func (s *Store) resolveConfig(ctx context.Context, query configQueryer, account, key string) (ConfigRelease, error) {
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
		WHERE config_key = ? AND effective_at <= UTC_TIMESTAMP(6) AND rollout_percent > ?
		ORDER BY effective_at DESC, id DESC LIMIT 1`, key, bucket))
	if contract == nil || (err != nil && !errors.Is(err, ErrNotFound)) {
		return release, err
	}
	if err == nil && contract.validate(release.Value) == nil {
		return release, nil
	}
	return contract.defaultRelease()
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
	if !ValidKey(input.Key, 48) {
		return ConfigRelease{}, ErrInvalid
	}
	return s.writeConfigRelease(ctx, operator, request, input, "publish_config")
}

func (s *Store) writeConfigRelease(ctx context.Context, operator Identity, request string, input configPublish, auditAction string) (ConfigRelease, error) {
	if !ValidKey(request, 96) || !validSave(input.Value) || input.RolloutPercent < 1 || input.RolloutPercent > 100 {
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
		if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = ?`, operator.ID).Scan(&role); err != nil {
			return ConfigRelease{}, err
		}
		if roleLevel(role) < roleLevel(Operator) {
			return ConfigRelease{}, ErrForbidden
		}
		var previousDigest []byte
		previous, err := scanConfig(tx.QueryRowContext(ctx, `SELECT `+configColumns+`, request_hash FROM config_releases
			WHERE operator_id = ? AND request_id = ?`, operator.ID, request), &previousDigest)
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
				// MySQL may normalize the numeric representation when it
				// stores JSON. Check the value a reader will actually get.
				var stored []byte
				if err := tx.QueryRowContext(ctx, `SELECT CAST(? AS JSON)`, string(input.Value)).Scan(&stored); err != nil {
					return ConfigRelease{}, err
				}
				if err := contract.validate(stored); err != nil {
					return ConfigRelease{}, fmt.Errorf("%w: stored config %q: %v", ErrInvalid, input.Key, err)
				}
			}
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO config_releases
			(config_key, operator_id, request_id, request_hash, effective_at, rollout_percent, format_version, value_data)
			VALUES (?, ?, ?, ?, COALESCE(?, UTC_TIMESTAMP(6)), ?, 1, ?)`, input.Key, operator.ID, request,
			digest[:], input.EffectiveAt, input.RolloutPercent, []byte(input.Value))
		if err != nil {
			return ConfigRelease{}, err
		}
		id, err := result.LastInsertId()
		if err != nil {
			return ConfigRelease{}, err
		}
		release, err := scanConfig(tx.QueryRowContext(ctx, `SELECT `+configColumns+` FROM config_releases WHERE id = ?`, id))
		if err != nil {
			return ConfigRelease{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
			VALUES (?, ?, ?, 'success', JSON_OBJECT('id', ?, 'rollout_percent', ?), UTC_TIMESTAMP(6))`,
			operator.ID, auditAction, release.Key, release.ID, release.RolloutPercent)
		return release, err
	})
}

func (a *API) registerConfigRoutes() {
	a.registerRuntimeSettings()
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
}
