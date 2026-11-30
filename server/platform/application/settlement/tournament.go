package settlement

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

type TournamentPayout struct {
	Tournament string `json:"tournament_id"`
	Winner     string `json:"winner_id"`
	Payout     Payout `json:"payout"`
}

// DeliverTournamentPayout completes the durable award staged with the final
// standing. Assets, the optional notice and completion commit together.
func DeliverTournamentPayout(ctx context.Context, db *sql.DB, currency string, notify Notify, intent TournamentPayout) error {
	if !keys.Valid(intent.Tournament, 64) || !keys.Valid(intent.Winner, 64) || intent.Payout.Validate() != nil {
		return postgres.ErrInvalid
	}
	_, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, tournaments.DeliverPayoutTx(ctx, tx, intent.Tournament, func(payout tournaments.PayoutState) error {
			if !payout.Closed || payout.Gold != intent.Payout.Gold || payout.Item != intent.Payout.Item {
				return postgres.ErrConflict
			}
			if payout.Winner != intent.Winner {
				removed, err := characters.WasRetiredTx(ctx, tx, intent.Winner)
				if err != nil {
					return err
				}
				if payout.Winner != "" || !removed {
					return postgres.ErrConflict
				}
			}
			if payout.Paid || payout.Winner == "" {
				return nil
			}
			winner := payout.Winner
			writers, owners, err := economy.LockCharacterOwners(ctx, tx, []string{winner})
			if err != nil {
				return err
			}
			if err := writers.For(winner).CreditReward(ctx, currency, "tournament", intent.Tournament, rewardCredits(currency, payout.Gold), payout.Item); err != nil {
				return rewardAssetError(err)
			}
			if notify == nil {
				return nil
			}
			return notify(ctx, tx, owners[winner], "tournament/"+intent.Tournament, "tournament_reward", map[string]any{
				"tournament_id": intent.Tournament, "character_id": winner, "gold": payout.Gold, "item": payout.Item,
			})
		})
	})
	return err
}
