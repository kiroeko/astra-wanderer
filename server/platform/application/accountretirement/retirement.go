package accountretirement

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
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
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

// OperatorAction identifies the audit entry preserved after account deletion.
const OperatorAction = "delete_player_account"

type PurgeData func(context.Context, *sql.Tx, string) error

// FullPlatformEffects coordinates the complete platform's account retirement.
// Assemblies with fewer installed modules select their own deletion.Effects.
func FullPlatformEffects(retireGuild, game PurgeData, evict func(context.Context, string) error) deletion.Effects {
	return deletion.Effects{
		Revoke: revokeDepartingAccount, Quiesce: evict, LockDependencies: lockAccountDeletionDependencies,
		Purge: func(ctx context.Context, tx *sql.Tx, account string) error {
			return purgeAccountDependencies(ctx, tx, account, retireGuild, game)
		},
	}
}

func revokeDepartingAccount(ctx context.Context, tx *sql.Tx, account string) error {
	if err := retireLinkedCredentials(ctx, tx, account); err != nil {
		return err
	}
	if err := presence.RetireAccountTx(ctx, tx, account); err != nil {
		return err
	}
	return inbox.AccountRetiringTx(ctx, tx, account)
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
func purgeAccountDependencies(ctx context.Context, tx *sql.Tx, account string, retireGuild PurgeData, game PurgeData) error {
	ids, err := characters.LockOwnedIDs(ctx, tx, account)
	if err != nil {
		return err
	}
	if err := RequireReleasedRoomsTx(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account rooms: %w", err)
	}
	if err := matchmaking.RetireAccountTx(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account matches: %w", accountMatchActivityError(err))
	}
	if err := parties.RetireAccountTx(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account party: %w", err)
	}
	if err := retireGuild(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account guild: %w", err)
	}
	if err := purgeAccountCommunication(ctx, tx, account, ids); err != nil {
		return fmt.Errorf("purge account communication: %w", err)
	}
	if err := purgeAccountEconomy(ctx, tx, account, ids); err != nil {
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
	return characters.DeleteOwned(ctx, tx, account)
}

func accountMatchActivityError(err error) error {
	if errors.Is(err, matchmaking.ErrBusy) {
		return deletion.ErrPending
	}
	return err
}

func RequireReleasedRoomsTx(ctx context.Context, tx *sql.Tx, account string) error {
	// Require the room host or the lease sweeper to finish. A committed lease
	// can appear expired while a timely renewal still holds the host row lock.
	placed, err := directory.HasAccountPlacementsTx(ctx, tx, account)
	if err != nil {
		return err
	}
	if placed {
		return deletion.ErrPending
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

func purgeAccountEconomy(ctx context.Context, tx *sql.Tx, account string, ids []string) error {
	// Keep provider/order purchase receipts and reward result digests. Neither
	// deleting a recipient nor recreating a login can make a payout reusable.
	if err := assets.PurgeCharactersTx(ctx, tx, ids); err != nil {
		return err
	}
	if err := results.RetireRoomRewardRecipientsTx(ctx, tx, ids); err != nil {
		return err
	}
	if err := trades.RetireCharactersTx(ctx, tx, ids); err != nil {
		return err
	}
	if err := seasons.RetireCharactersTx(ctx, tx, ids); err != nil {
		return err
	}
	if err := tournaments.RetireCharactersTx(ctx, tx, ids); err != nil {
		return err
	}
	if err := characters.RecordDeletedIDs(ctx, tx, ids); err != nil {
		return err
	}
	if err := updates.ScrubCombinedUpdateReceiptsTx(ctx, tx, account, ids); err != nil {
		return err
	}
	return staff.AnonymizeAccountHistoryTx(ctx, tx, account, ids, OperatorAction)
}
