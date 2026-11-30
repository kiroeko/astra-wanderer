package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/application/accountretirement"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
)

// ErrAccountDeletionPending tells the durable worker to retry after room and match activity settles.
var ErrAccountDeletionPending = deletion.ErrPending

func (s *Store) accountDeletion(game AccountPurgeGameData, evict func(context.Context, string) error) *deletion.Service {
	return deletion.New(s.db, s.passwords, accountretirement.FullPlatformEffects(s.Guilds.RetireAccountTx, game, evict))
}

func (a *API) RunAccountDeletions(ctx context.Context) { a.deletions.Run(ctx, a.logger) }
