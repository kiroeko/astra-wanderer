package backend

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

func (s *Store) publishConfig(ctx context.Context, operator Identity, request string, input configs.Publication) (configs.Release, error) {
	return s.writeAuthorizedConfig(ctx, operator, "publish_config", func(tx *sql.Tx) (configs.Release, bool, error) {
		return s.Configs.PublishTx(ctx, tx, operator.ID, request, input)
	})
}

func (s *Store) resetConfig(ctx context.Context, operator Identity, request, key string) (configs.Release, error) {
	return s.writeAuthorizedConfig(ctx, operator, "reset_config", func(tx *sql.Tx) (configs.Release, bool, error) {
		return s.Configs.ResetTx(ctx, tx, operator.ID, request, key)
	})
}

func (s *Store) publishRuntimeConfig(ctx context.Context, operator Identity, request, key string, value json.RawMessage) (configs.Release, error) {
	return s.writeAuthorizedConfig(ctx, operator, "set_runtime_setting", func(tx *sql.Tx) (configs.Release, bool, error) {
		return s.Configs.SaveRuntimeTx(ctx, tx, operator.ID, request, key, value)
	})
}

func (s *Store) writeAuthorizedConfig(ctx context.Context, operator Identity, action string,
	write func(*sql.Tx) (configs.Release, bool, error),
) (configs.Release, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (configs.Release, error) {
		if err := lockAccounts(ctx, tx, operator.ID); err != nil {
			return configs.Release{}, err
		}
		var role Role
		if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1`, operator.ID).Scan(&role); err != nil {
			return configs.Release{}, err
		}
		if roleLevel(role) < roleLevel(Operator) {
			return configs.Release{}, ErrForbidden
		}
		release, created, err := write(tx)
		if err != nil || !created {
			return release, err
		}
		details := struct {
			ID      string `json:"id"`
			Rollout int    `json:"rollout_percent"`
			Segment string `json:"segment_id,omitempty"`
		}{release.ID, release.RolloutPercent, release.SegmentID}
		return release, writeCompletedAudit(ctx, tx, operator.ID, action, release.Key, details)
	})
}
