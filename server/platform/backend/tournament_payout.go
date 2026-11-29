package backend

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const tournamentRewardPrefix = "championship."

type tournamentPayoutIntent struct {
	Tournament string `json:"tournament_id"`
	Winner     string `json:"winner_id"`
	Payout     Payout `json:"payout"`
}

func tournamentRewardKey(id string) string { return tournamentRewardPrefix + id }

// stageTournamentPayout records the asset obligation in the same transaction
// as the final standing. The reward worker fulfills it independently.
func stageTournamentPayout(ctx context.Context, tx *sql.Tx, event tournaments.Instance, winner string) error {
	intent := &tournamentPayoutIntent{Tournament: event.ID, Winner: winner, Payout: Payout{Gold: event.RewardGold, Item: event.RewardItem}}
	encoded, err := json.Marshal(rewardIntent{FormatVersion: rewardIntentFormat, Championship: intent})
	if err != nil {
		return err
	}
	digest := sha256.Sum256(encoded)
	_, err = tx.ExecContext(ctx, `INSERT INTO reward_outbox (result_id, mode_key, tournament_id, count_win, occurred_at, payload, payload_hash, retry_at)
		VALUES ($1, $2, $3, FALSE, $4, $5, $6, statement_timestamp())`,
		tournamentRewardKey(event.ID), event.Mode, event.ID, event.EndsAt, string(encoded), digest[:])
	return err
}

func (s *Store) deliverTournamentPayout(ctx context.Context, intent tournamentPayoutIntent) error {
	if !ValidKey(intent.Tournament, 64) || !ValidKey(intent.Winner, 64) || intent.Payout.Validate() != nil {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		var winner string
		var closed, paid bool
		var payout Payout
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(winner_id, ''), settled_at IS NOT NULL, payout_completed_at IS NOT NULL,
			reward_gold, reward_item, reward_qty FROM tournaments WHERE id = $1 FOR UPDATE`, intent.Tournament).
			Scan(&winner, &closed, &paid, &payout.Gold, &payout.Item.Key, &payout.Item.Quantity)
		if err != nil {
			return struct{}{}, err
		}
		if !closed || payout != intent.Payout {
			return struct{}{}, ErrConflict
		}
		if winner != intent.Winner {
			var removed bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deleted_characters WHERE id = $1)`, intent.Winner).
				Scan(&removed); err != nil {
				return struct{}{}, err
			}
			if winner != "" || !removed {
				return struct{}{}, ErrConflict
			}
		}
		if paid {
			return struct{}{}, nil
		}
		if winner != "" {
			if err := payTournament(ctx, tx, intent.Tournament, winner, payout); err != nil {
				return struct{}{}, err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE tournaments SET payout_completed_at = statement_timestamp() WHERE id = $1`, intent.Tournament)
		return struct{}{}, err
	})
	return err
}

func payTournament(ctx context.Context, tx *sql.Tx, tournament, winner string, payout Payout) error {
	owners, err := lockEconomyCharacters(ctx, tx, []string{winner})
	if err != nil {
		return err
	}
	if payout.Item.Quantity > 0 {
		if err := assets.AddItem(ctx, tx, winner, payout.Item); err != nil {
			return rewardItemError(err)
		}
	}
	if _, err := applyWalletAndRecord(ctx, tx, winner, "tournament", tournament, goldWalletDelta(payout.Gold), payout.Item); err != nil {
		return rewardWalletError(err)
	}
	return inbox.NotifyTx(ctx, tx, owners[winner], "tournament/"+tournament, "tournament_reward", map[string]any{
		"tournament_id": tournament, "character_id": winner, "gold": payout.Gold, "item": payout.Item,
	})
}
