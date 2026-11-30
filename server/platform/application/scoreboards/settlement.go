package scoreboards

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

// CharacterResult is a trusted match result for a character-based board.
// The reward is issued for the submitted result even if a best-score board
// retains an earlier entry. The game decides whether the result merits it.
type CharacterResult struct {
	BoardID, CharacterID, RequestKey string
	WindowID                         uint64
	Score, Secondary                 int64
	Credits                          assets.WalletAmounts
	Item                             assets.ItemStack
}

// SettleCharacterResult commits the score, reward and both receipts together.
// The score key is reserved for these exact terms across retries and resets.
func SettleCharacterResult(ctx context.Context, db *sql.DB, primaryCurrency string, result CharacterResult) (scoreboards.Submission, error) {
	if db == nil || !assets.ValidCurrency(primaryCurrency) {
		return scoreboards.Submission{}, postgres.ErrInvalid
	}
	terms, err := json.Marshal(struct {
		Currency string
		Credits  assets.WalletAmounts `json:",omitempty"`
		Item     assets.ItemStack
	}{primaryCurrency, result.Credits, result.Item})
	if err != nil {
		return scoreboards.Submission{}, err
	}
	digest := sha256.Sum256(terms)
	return postgres.InTx(ctx, db, func(tx *sql.Tx) (scoreboards.Submission, error) {
		board, err := scoreboards.LockBoardTx(ctx, tx, result.BoardID)
		if err != nil {
			return scoreboards.Submission{}, err
		}
		writers, _, err := economy.LockCharacterOwners(ctx, tx, []string{result.CharacterID})
		if err != nil {
			return scoreboards.Submission{}, err
		}
		submitted, err := board.Submit(ctx, scoreboards.ScoreCommand{
			ParticipantID: result.CharacterID, RequestKey: result.RequestKey, WindowID: result.WindowID,
			Score: result.Score, Secondary: result.Secondary, EffectDigest: &digest,
		})
		if err != nil {
			return scoreboards.Submission{}, err
		}
		err = writers.For(result.CharacterID).CreditReward(ctx, primaryCurrency, "scoreboard", result.BoardID+"/"+result.RequestKey, result.Credits, result.Item)
		return submitted, economy.AssetError(err)
	})
}
