package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/trades"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/updates"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	characterstore "github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/announcements"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/presence"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/parties"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/results"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// ErrAccountDeletionPending tells the durable worker to retry after room and
// match activity has settled. The account stays inaccessible while it waits.
var ErrAccountDeletionPending = deletion.ErrPending

func (s *Store) accountDeletion(game AccountPurgeGameData, evict func(context.Context, string) error) *deletion.Service {
	return deletion.New(s.db, s.passwords, deletion.Effects{
		Revoke: revokeDepartingAccount, Quiesce: evict, LockDependencies: lockAccountDeletionDependencies,
		Purge: func(ctx context.Context, tx *sql.Tx, account string) error {
			return s.purgeAccountDependencies(ctx, tx, account, game)
		},
	})
}

func (a *API) RunAccountDeletions(ctx context.Context) { a.deletions.Run(ctx, a.logger) }

func revokeDepartingAccount(ctx context.Context, tx *sql.Tx, account string) error {
	if err := retireLinkedCredentials(ctx, tx, account); err != nil {
		return err
	}
	if err := presence.RetireAccountTx(ctx, tx, account); err != nil {
		return err
	}
	return markLive(ctx, tx, inbox.Topic(account))
}

func retireLinkedCredentials(ctx context.Context, tx *sql.Tx, account string) error {
	if err := identity.RetireProviderIdentitiesTx(ctx, tx, account); err != nil {
		return err
	}
	return identity.RetirePasswordResetsTx(ctx, tx, account)
}

func lockAccountDeletionDependencies(ctx context.Context, tx *sql.Tx, account string) error {
	if err := matchmaking.LockAccountActivityTx(ctx, tx); err != nil {
		return accountMatchActivityError(err)
	}
	return tournaments.LockForAccountRetirementTx(ctx, tx, account)
}

// purgeAccountDependencies runs after live eviction and under the account lock.
func (s *Store) purgeAccountDependencies(ctx context.Context, tx *sql.Tx, account string, game AccountPurgeGameData) error {
	characters, err := characterstore.LockOwnedIDs(ctx, tx, account)
	if err != nil {
		return err
	}
	if err := checkAccountRoomsReleased(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account rooms: %w", err)
	}
	if err := matchmaking.RetireAccountTx(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account matches: %w", accountMatchActivityError(err))
	}
	if err := parties.RetireAccountTx(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account party: %w", err)
	}
	if err := s.Guilds.RetireAccountTx(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account guild: %w", err)
	}
	if err := purgeAccountCommunication(ctx, tx, account, characters); err != nil {
		return fmt.Errorf("purge account communication: %w", err)
	}
	if err := purgeAccountEconomy(ctx, tx, account, characters); err != nil {
		return fmt.Errorf("purge account economy: %w", err)
	}
	if game != nil {
		if err := game(ctx, tx, account); err != nil {
			return fmt.Errorf("purge game account data: %w", err)
		}
	}
	if err := staff.RetireAccountManagementTx(ctx, tx, account); err != nil {
		return err
	}
	if err := retireLinkedCredentials(ctx, tx, account); err != nil {
		return err
	}
	if err := worlds.DeleteOwnedTx(ctx, tx, account); err != nil {
		return err
	}
	return characterstore.DeleteOwned(ctx, tx, account)
}

func accountMatchActivityError(err error) error {
	if errors.Is(err, matchmaking.ErrBusy) {
		return ErrAccountDeletionPending
	}
	return err
}

func checkAccountRoomsReleased(ctx context.Context, tx *sql.Tx, account string) error {
	// Require the room host or the lease sweeper to finish. A committed lease
	// can appear expired while a timely renewal still holds the host row lock.
	placed, err := directory.HasAccountPlacementsTx(ctx, tx, account)
	if err != nil {
		return err
	}
	if placed {
		return ErrAccountDeletionPending
	}
	return nil
}

func purgeAccountCommunication(ctx context.Context, tx *sql.Tx, account string, characters []string) error {
	if err := chat.RetireAccountTx(ctx, tx, account); err != nil {
		return err
	}
	if err := presence.RetireAccountTx(ctx, tx, account); err != nil {
		return err
	}
	if err := relationships.RetireAccountTx(ctx, tx, account); err != nil {
		return err
	}
	if err := announcements.DeleteRecipient(ctx, tx, account); err != nil {
		return err
	}
	offers, err := trades.DepartingOfferIDsTx(ctx, tx, characters)
	if err != nil {
		return err
	}
	return inbox.RetireAccountTx(ctx, tx, account, offers)
}

func purgeAccountEconomy(ctx context.Context, tx *sql.Tx, account string, characters []string) error {
	// Keep provider/order purchase receipts and reward result digests. Neither
	// deleting a recipient nor recreating a login can make a payout reusable.
	if err := assets.DeleteBalancesInTx(ctx, tx, characters); err != nil {
		return err
	}
	if err := results.RetireRoomRewardRecipientsTx(ctx, tx, characters); err != nil {
		return err
	}
	if err := assets.DeleteHistoryInTx(ctx, tx, characters); err != nil {
		return err
	}
	if err := trades.RetireCharactersTx(ctx, tx, characters); err != nil {
		return err
	}
	if err := seasons.RetireCharactersTx(ctx, tx, characters); err != nil {
		return err
	}
	if err := tournaments.RetireCharactersTx(ctx, tx, characters); err != nil {
		return err
	}
	if err := characterstore.RecordDeletedIDs(ctx, tx, characters); err != nil {
		return err
	}
	if err := updates.ScrubCombinedUpdateReceiptsTx(ctx, tx, account, characters); err != nil {
		return err
	}
	return staff.AnonymizeAccountHistoryTx(ctx, tx, account, characters, deletePlayerAccountAction)
}
