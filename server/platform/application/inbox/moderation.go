// Package inbox coordinates durable inbox and operator audit writes.
package inbox

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	domain "github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type Moderation struct {
	db *sql.DB
	domain.Repository
}

func NewModeration(db *sql.DB) (Moderation, error) {
	if db == nil {
		return Moderation{}, errors.New("inbox moderation requires a database")
	}
	return Moderation{db: db, Repository: domain.New(db)}, nil
}

func (m Moderation) DeleteNotice(ctx context.Context, actor identity.Identity, id int64, reason string) error {
	_, err := postgres.InTx(ctx, m.db, func(tx *sql.Tx) (struct{}, error) {
		if err := staff.RequireActiveAdminTx(ctx, tx, actor.ID); err != nil {
			return struct{}{}, err
		}
		account, changed, err := domain.DeleteOperatorTx(ctx, tx, id)
		if err != nil || !changed {
			return struct{}{}, err
		}
		return struct{}{}, staff.WriteCompletedAuditTx(ctx, tx, actor.ID, "delete_notification", strconv.FormatInt(id, 10), struct {
			AccountID string `json:"account_id"`
			Reason    string `json:"reason"`
		}{account, reason})
	})
	return err
}
