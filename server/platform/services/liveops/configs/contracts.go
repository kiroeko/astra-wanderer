package configs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/jsondoc"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Definition is registered by trusted application code. The default, if
// supplied, is a complete value returned when there is no valid active release.
type Definition struct {
	Key          string          `json:"key"`
	Schema       json.RawMessage `json:"schema"`
	DefaultValue json.RawMessage `json:"default_value,omitempty"`
}

type configContract struct {
	definition Definition
	schema     *jsonschema.Schema
}

type configQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func parseConfigContract(definition Definition) (*configContract, error) {
	if !keys.Valid(definition.Key, 48) || len(definition.Schema) > 64<<10 {
		return nil, ErrInvalid
	}
	document, err := jsondoc.Decode(definition.Schema)
	if err != nil {
		return nil, err
	}
	if _, object := document.(map[string]any); !object {
		return nil, fmt.Errorf("%w: schema must be an object", ErrInvalid)
	}
	url := "https://astra.invalid/configs/" + definition.Key
	schema, err := jsondoc.Compile(url, document)
	if err != nil {
		return nil, err
	}
	definition.Schema, err = json.Marshal(document)
	if err != nil {
		return nil, err
	}
	contract := &configContract{definition: definition, schema: schema}
	if len(definition.DefaultValue) != 0 {
		if !validObject(definition.DefaultValue) {
			return nil, fmt.Errorf("%w: default must be a configuration object", ErrInvalid)
		}
		value, err := jsondoc.Decode(definition.DefaultValue)
		if err != nil {
			return nil, err
		}
		if err := schema.Validate(value); err != nil {
			return nil, fmt.Errorf("invalid default: %w", err)
		}
		contract.definition.DefaultValue, err = json.Marshal(value)
		if err != nil {
			return nil, err
		}
	}
	return contract, nil
}

func (c *configContract) validate(value json.RawMessage) error {
	doc, err := jsondoc.Decode(value)
	if err != nil {
		return err
	}
	return c.schema.Validate(doc)
}

// Register installs one immutable definition for the database. Identical
// registrations on additional hosts are safe. A different contract needs a new
// key so that hosts and published content agree on its interpretation.
func (s *Repository) Register(ctx context.Context, definition Definition) error {
	contract, err := parseConfigContract(definition)
	if err != nil {
		return fmt.Errorf("config %q: %w", definition.Key, err)
	}
	encoded, err := json.Marshal(contract.definition)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(encoded)
	_, err = inTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := ensureConfigContract(ctx, tx, definition.Key); err != nil {
			return struct{}{}, err
		}
		var previous []byte
		err := tx.QueryRowContext(ctx, `SELECT definition_hash FROM config_contracts
			WHERE config_key = $1 FOR UPDATE`, definition.Key).Scan(&previous)
		if err != nil {
			return struct{}{}, err
		}
		if len(previous) != 0 {
			if !bytes.Equal(previous, digest[:]) {
				return struct{}{}, fmt.Errorf("%w: different contract already registered for %q", ErrConflict, definition.Key)
			}
			return struct{}{}, nil
		}
		var defaultValue any
		if len(contract.definition.DefaultValue) != 0 {
			defaultValue = string(contract.definition.DefaultValue)
		}
		// The contracts themselves keep exact numeric literals so a host
		// loading a definition applies the same limits as its registrar.
		_, err = tx.ExecContext(ctx, `UPDATE config_contracts SET definition_hash = $1, schema_data = $2, default_data = $3
			WHERE config_key = $4`, digest[:], string(contract.definition.Schema), defaultValue, definition.Key)
		if err == nil {
			err = s.notify(ctx, tx, definition.Key)
		}
		return struct{}{}, err
	})
	if err == nil {
		s.configSchemas.Store(definition.Key, contract)
	}
	return err
}

func ensureConfigContract(ctx context.Context, tx *sql.Tx, key string) error {
	// The conflict update acquires the same row lock used by reset. This
	// serializes new releases, contract registration and resets for one key.
	_, err := tx.ExecContext(ctx, `INSERT INTO config_contracts (config_key) VALUES ($1)
		ON CONFLICT (config_key) DO UPDATE SET config_key = EXCLUDED.config_key`, key)
	return err
}

func (s *Repository) configContract(ctx context.Context, query configQueryer, key string) (*configContract, error) {
	if cached, ok := s.configSchemas.Load(key); ok {
		return cached.(*configContract), nil
	}
	definition := Definition{Key: key}
	var schemaData, defaultData []byte
	err := query.QueryRowContext(ctx, `SELECT schema_data, default_data FROM config_contracts
		WHERE config_key = $1 AND schema_data IS NOT NULL`, key).Scan(&schemaData, &defaultData)
	if isMissing(err) {
		// A consumer can register a definition after a free-form key was used.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	definition.Schema, definition.DefaultValue = schemaData, defaultData
	contract, err := parseConfigContract(definition)
	if err != nil {
		return nil, fmt.Errorf("load config contract %q: %w", key, err)
	}
	cached, _ := s.configSchemas.LoadOrStore(key, contract)
	return cached.(*configContract), nil
}

func (s *Repository) Definitions(ctx context.Context) ([]Definition, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT config_key, schema_data, default_data FROM config_contracts
		WHERE schema_data IS NOT NULL ORDER BY config_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	definitions := make([]Definition, 0)
	for rows.Next() {
		var definition Definition
		var schemaData, defaultData []byte
		if err := rows.Scan(&definition.Key, &schemaData, &defaultData); err != nil {
			return nil, err
		}
		definition.Schema, definition.DefaultValue = schemaData, defaultData
		definitions = append(definitions, definition)
	}
	return definitions, rows.Err()
}

func (c *configContract) defaultRelease() (Release, error) {
	if len(c.definition.DefaultValue) == 0 {
		return Release{}, ErrNotFound
	}
	return Release{Key: c.definition.Key, RolloutPercent: 100, FormatVersion: 1,
		Value: slices.Clone(c.definition.DefaultValue), Default: true}, nil
}
