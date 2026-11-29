package backend

import (
	"context"

	inboxapp "github.com/kiroeko/astra-wanderer/server/platform/application/inbox"
	inboxhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

func (a *API) registerInboxRoutes() error {
	moderation, err := inboxapp.NewModeration(a.store.db)
	if err != nil {
		return err
	}
	if err := inboxhttp.RegisterPlayer(a.Protect, a.inboxOperations()); err != nil {
		return err
	}
	return inboxhttp.RegisterOperator(a.operator, moderation)
}

func (a *API) inboxOperations() inboxhttp.PlayerUseCases {
	return inboxhttp.PlayerUseCases{
		List: func(ctx context.Context, user Identity, after uint64, unread bool) ([]inbox.Notification, error) {
			return runGameOperation(a, ctx, user, "notifications.list", NotificationPageHookInput{After: after, Unread: unread},
				func(ctx context.Context, projected NotificationPageHookInput) ([]inbox.Notification, error) {
					return a.store.Inbox.List(ctx, user.ID, projected.After, projected.Unread)
				})
		},
		MarkRead: func(ctx context.Context, user Identity, id uint64) error {
			target := NotificationHookInput{id}
			return runGameOperationEmpty(a, ctx, user, "notifications.read", target,
				func(ctx context.Context, projected NotificationHookInput) error {
					if projected != target {
						return ErrInvalid
					}
					return a.store.Inbox.MarkRead(ctx, user.ID, id)
				})
		},
		Delete: func(ctx context.Context, user Identity, ids []uint64) error {
			return runGameOperationEmpty(a, ctx, user, "notifications.delete", NotificationIDsHookInput{IDs: ids},
				func(ctx context.Context, projected NotificationIDsHookInput) error {
					return a.store.Inbox.Delete(ctx, user.ID, projected.IDs)
				})
		},
	}
}
