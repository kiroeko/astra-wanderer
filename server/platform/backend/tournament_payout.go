package backend

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/results"

	"github.com/kiroeko/astra-wanderer/server/platform/application/settlement"
)

type tournamentPayoutIntent = settlement.TournamentPayout

func tournamentRewardKey(id string) string { return settlement.TournamentRewardPrefix + id }

// stageTournamentPayout records the asset obligation in the same transaction
// as the final standing. The reward worker fulfills it independently.
func stageTournamentPayout(ctx context.Context, tx *sql.Tx, event tournaments.Instance, winner string) error {
	intent := &tournamentPayoutIntent{Tournament: event.ID, Winner: winner, Payout: Payout{Gold: event.RewardGold, Item: event.RewardItem}}
	encoded, err := json.Marshal(rewardIntent{FormatVersion: rewardIntentFormat, Championship: intent})
	if err != nil {
		return err
	}
	digest := sha256.Sum256(encoded)
	return results.StageTournamentRewardTx(ctx, tx, event.ID, results.RewardJob{
		ID: tournamentRewardKey(event.ID), Mode: event.Mode, OccurredAt: event.EndsAt, Payload: encoded, PayloadHash: digest,
	})
}

func (s *Store) deliverTournamentPayout(ctx context.Context, intent tournamentPayoutIntent) error {
	return settlement.DeliverTournamentPayout(ctx, s.db, GoldCurrency, inbox.NotifyTx, intent)
}

func pendingTournamentWins(ctx context.Context, tx *sql.Tx, t tournaments.Instance) (bool, error) {
	return results.PendingWinsTx(ctx, tx, t.Mode, t.StartsAt, t.EndsAt)
}
