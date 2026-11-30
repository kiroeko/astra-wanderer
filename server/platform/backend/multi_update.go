package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/application/multiupdate"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/updates"
)

const multiUpdateSource = updates.LedgerSource

type AccountDisplayNameUpdate = multiupdate.AccountDisplayNameUpdate
type WalletUpdate = multiupdate.WalletUpdate
type MultiUpdateRequest = multiupdate.Request
type MultiUpdateResult = multiupdate.Result

func (s *Store) MultiUpdate(ctx context.Context, request MultiUpdateRequest) (MultiUpdateResult, error) {
	return multiupdate.Apply(ctx, s.db, GoldCurrency, request)
}
