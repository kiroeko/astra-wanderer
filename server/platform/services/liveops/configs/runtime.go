package configs

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

const RuntimePrefix = "/runtime/"

// RuntimeValue reads an infrastructure setting with no audience filtering.
func (s *Repository) RuntimeValue(ctx context.Context, key string) (string, json.RawMessage, error) {
	if !validRuntimeKey(key) {
		return "", nil, ErrInvalid
	}
	var revision string
	var value []byte
	err := s.db.QueryRowContext(ctx, `SELECT id::text, value_data FROM config_releases
        WHERE config_key = $1 ORDER BY effective_at DESC, id DESC LIMIT 1`, RuntimePrefix+key).Scan(&revision, &value)
	if isMissing(err) {
		return "", nil, ErrNotFound
	}
	return revision, value, err
}

// SaveRuntimeTx writes an immediate setting under the caller's writer lock.
func (s *Repository) SaveRuntimeTx(ctx context.Context, tx *sql.Tx, operator, request, key string, value json.RawMessage) (Release, bool, error) {
	if !validRuntimeKey(key) {
		return Release{}, false, ErrInvalid
	}
	return s.writeRelease(ctx, tx, operator, request, Publication{
		Key: RuntimePrefix + key, RolloutPercent: 100, Value: value,
	}, true)
}

func validRuntimeKey(key string) bool { return keys.Valid(key, 48-len(RuntimePrefix)) }
