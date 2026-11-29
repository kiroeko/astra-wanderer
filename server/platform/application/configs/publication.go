// Package configs coordinates configuration releases and operator audit.
package configs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	domain "github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

type Publication struct {
	db    *sql.DB
	store *domain.Repository
}

func NewPublication(db *sql.DB, store *domain.Repository) (Publication, error) {
	if db == nil || store == nil {
		return Publication{}, errors.New("config publication requires a database and config repository")
	}
	return Publication{db: db, store: store}, nil
}

func (p Publication) Publish(ctx context.Context, actor identity.Identity, request string, input domain.Publication) (domain.Release, error) {
	return p.write(ctx, actor, "publish_config", func(tx *sql.Tx) (domain.Release, bool, error) {
		return p.store.PublishTx(ctx, tx, actor.ID, request, input)
	})
}

func (p Publication) Reset(ctx context.Context, actor identity.Identity, request, key string) (domain.Release, error) {
	return p.write(ctx, actor, "reset_config", func(tx *sql.Tx) (domain.Release, bool, error) {
		return p.store.ResetTx(ctx, tx, actor.ID, request, key)
	})
}

func (p Publication) SaveRuntime(ctx context.Context, actor identity.Identity, request, key string, value json.RawMessage) (domain.Release, error) {
	return p.write(ctx, actor, "set_runtime_setting", func(tx *sql.Tx) (domain.Release, bool, error) {
		return p.store.SaveRuntimeTx(ctx, tx, actor.ID, request, key, value)
	})
}

func (p Publication) write(ctx context.Context, actor identity.Identity, action string,
	change func(*sql.Tx) (domain.Release, bool, error),
) (domain.Release, error) {
	return postgres.InTx(ctx, p.db, func(tx *sql.Tx) (domain.Release, error) {
		if err := identity.LockAccounts(ctx, tx, actor.ID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				err = domain.ErrNotFound
			}
			return domain.Release{}, err
		}
		var role identity.Role
		if err := tx.QueryRowContext(ctx, "SELECT role FROM accounts WHERE id = $1", actor.ID).Scan(&role); err != nil {
			return domain.Release{}, err
		}
		if role.Level() < identity.Operator.Level() {
			return domain.Release{}, identity.ErrForbidden
		}
		release, created, err := change(tx)
		if err != nil || !created {
			return release, err
		}
		details := struct {
			ID      string `json:"id"`
			Rollout int    `json:"rollout_percent"`
			Segment string `json:"segment_id,omitempty"`
		}{release.ID, release.RolloutPercent, release.SegmentID}
		return release, staff.WriteCompletedAuditTx(ctx, tx, actor.ID, action, release.Key, details)
	})
}
