package backend

import (
	"context"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/streams"
)

func (a *API) runExpiry(ctx context.Context, name string, work func(context.Context) error) {
	jobs.Periodic(ctx, time.Minute, time.Second, nil, func(attempt context.Context) {
		if err := work(attempt); err != nil && ctx.Err() == nil {
			a.logger.Warn("Expired records could not be cleaned up", "task", name, "error", err)
		}
	})
}

func (a *API) RunChatExpiry(ctx context.Context) {
	a.runExpiry(ctx, "chat", func(work context.Context) error {
		return errors.Join(a.store.Chat.PrunePresence(work), a.store.Chat.PruneDeliveries(work))
	})
}

func (a *API) RunOnlineNotificationExpiry(ctx context.Context) {
	a.runExpiry(ctx, "online notifications", func(work context.Context) error {
		return inbox.PruneOnline(work, a.store.db)
	})
}

func (a *API) RunStreamExpiry(ctx context.Context) {
	a.runExpiry(ctx, "realtime streams", func(work context.Context) error {
		return streams.Prune(work, a.store.db)
	})
}

func (a *API) RunRealtimeDisconnectExpiry(ctx context.Context) {
	a.runExpiry(ctx, "realtime disconnects", a.store.pruneRealtimeDisconnects)
}

func (a *API) RunAccountReceiptExpiry(ctx context.Context) {
	a.runExpiry(ctx, "account deletion receipts", a.store.pruneAccountDeletionReceipts)
}
