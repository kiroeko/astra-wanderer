package objectives

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

const (
	InProgress = "in_progress"
	Claimable  = "claimable"
	Claimed    = "claimed"
)

var (
	ErrLocked = &httpapi.HTTPError{Status: http.StatusConflict, Code: "achievement_not_unlocked",
		Message: "complete the achievement before claiming its reward"}
)

type ClaimReceipt struct {
	Key       string             `json:"key"`
	Reward    []assets.ItemStack `json:"reward"`
	ClaimedAt time.Time          `json:"claimed_at"`
	Mail      []assets.Mail      `json:"mail,omitempty"`
}

func (receipt ClaimReceipt) validDelivery() bool {
	delivery := assets.Delivery{RewardBundle: assets.RewardBundle{Items: receipt.Reward}, Mail: receipt.Mail}
	return (len(receipt.Reward) == 0 || backpack.ValidRewardItems(receipt.Reward)) && delivery.Valid()
}

type View struct {
	Definition
	Count       int        `json:"count"`
	Active      bool       `json:"active"`
	Status      string     `json:"status,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	ClaimedAt   *time.Time `json:"claimed_at,omitempty"`
}

func (catalog Catalog) RegisterRoutes(protect httpapi.Player, db *sql.DB, state ReadState) {
	protect("GET /v1/player-save/objectives", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		views, err := catalog.Views(r.Context(), db, user.ID, false, state)
		return httpjson.OK(w, views, err)
	})
	protect("GET /v1/player-save/achievements", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		views, err := catalog.Views(r.Context(), db, user.ID, true, state)
		return httpjson.OK(w, views, err)
	})
	protect("POST /v1/player-save/achievements/{achievement}/claim", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		receipt, err := catalog.Claim(r.Context(), db, user, r.PathValue("achievement"), state)
		return httpjson.OK(w, receipt, backpack.HTTPError(err))
	})
}

func (catalog Catalog) Views(ctx context.Context, db objectiveReader, account string, achievementsOnly bool, state ReadState) ([]View, error) {
	rules := catalog.Definitions()
	if achievementsOnly {
		rules = slices.DeleteFunc(rules, func(rule Definition) bool { return rule.Kind != Achievement })
	}
	views := make([]View, 0, len(rules))
	if len(rules) == 0 {
		return views, nil
	}
	facts, err := readObjectiveFacts(ctx, db, account, rules, state)
	if err != nil {
		return nil, err
	}
	tallies, err := ReadTallies(ctx, db, account)
	if err != nil {
		return nil, err
	}
	progress := make(map[string]Tally, len(tallies))
	for _, tally := range tallies {
		progress[tally.Key] = tally
	}
	now := time.Now()
	for _, rule := range rules {
		tally := progress[rule.Key]
		view := View{Definition: rule, Count: rule.progress(tally, facts),
			Active: rule.active(now) && (rule.MinPlayerLevel <= 1 || facts.playerLevel >= rule.MinPlayerLevel), CompletedAt: tally.CompletedAt}
		if rule.Kind == Achievement {
			switch {
			case tally.Claim != nil:
				view.Status, view.ClaimedAt, view.Reward = Claimed, &tally.Claim.ClaimedAt, tally.Claim.Reward
			case view.Count >= rule.Target:
				view.Status = Claimable
			default:
				view.Status = InProgress
			}
		}
		views = append(views, view)
	}
	return views, nil
}

func readObjectiveTally(ctx context.Context, db RowReader, account, key string) (Tally, error) {
	tally, err := scanObjective(db.QueryRowContext(ctx, `SELECT `+objectiveColumns+`
		FROM player_objective_progress WHERE account_id=$1 AND objective_key=$2`, account, key))
	if postgres.IsMissing(err) {
		return Tally{}, nil
	}
	return tally, err
}

func completed(ctx context.Context, db objectiveReader, account string, rule Definition, tally Tally, state ReadState) (bool, error) {
	if tally.CompletedAt != nil {
		return true, nil
	}
	facts, err := readObjectiveFacts(ctx, db, account, []Definition{rule}, state)
	return rule.progress(tally, facts) >= rule.Target, err
}

func (catalog Catalog) Completed(ctx context.Context, db objectiveReader, account, key string, state ReadState) (bool, error) {
	rule, found := catalog.find(key)
	if !found {
		return false, nil
	}
	tally, err := readObjectiveTally(ctx, db, account, key)
	if err != nil {
		return false, err
	}
	return completed(ctx, db, account, rule, tally, state)
}

func (catalog Catalog) Claim(ctx context.Context, db *sql.DB, user identity.Identity, key string, state ReadState) (ClaimReceipt, error) {
	if !keys.Valid(key, 64) {
		return ClaimReceipt{}, postgres.ErrInvalid
	}
	return postgres.InTx(ctx, db, func(tx *sql.Tx) (ClaimReceipt, error) {
		return catalog.claimTx(ctx, tx, user, key, state)
	})
}

func (catalog Catalog) claimTx(ctx context.Context, tx *sql.Tx, user identity.Identity, key string, state ReadState) (ClaimReceipt, error) {
	if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
		return ClaimReceipt{}, err
	}
	if err := identity.LockGameSession(ctx, tx, user); err != nil {
		return ClaimReceipt{}, err
	}
	tally, err := readObjectiveTally(ctx, tx, user.ID, key)
	if err != nil {
		return ClaimReceipt{}, err
	}
	if tally.Claim != nil {
		return *tally.Claim, nil
	}
	rule, found := catalog.find(key)
	if !found || rule.Kind != Achievement {
		return ClaimReceipt{}, postgres.ErrNotFound
	}
	earned, err := completed(ctx, tx, user.ID, rule, tally, state)
	if err != nil {
		return ClaimReceipt{}, err
	}
	if !earned {
		return ClaimReceipt{}, ErrLocked
	}
	writer, err := backpack.LockTx(ctx, tx, user.ID)
	if err != nil {
		return ClaimReceipt{}, err
	}
	delivery, err := writer.DeliverReward(ctx, assets.GoldCurrency, "achievement", rule.Key, nil, rule.Reward)
	if err != nil {
		return ClaimReceipt{}, err
	}
	if delivery.Items == nil {
		delivery.Items = []assets.ItemStack{}
	}
	claim, err := json.Marshal(ClaimReceipt{Key: key, Reward: delivery.Items, Mail: delivery.Mail})
	if err != nil {
		return ClaimReceipt{}, err
	}
	var encoded []byte
	err = tx.QueryRowContext(ctx, `INSERT INTO player_objective_progress AS p (account_id,objective_key,progress,completed_at,claim_receipt)
		SELECT $1,$2::varchar,$3,claimed_at,$4::jsonb || jsonb_build_object('claimed_at',claimed_at)
		FROM (SELECT statement_timestamp() AS claimed_at) AS claim
		ON CONFLICT (account_id,objective_key) DO UPDATE SET progress=EXCLUDED.progress,
		completed_at=COALESCE(p.completed_at,EXCLUDED.completed_at),claim_receipt=EXCLUDED.claim_receipt
		WHERE p.claim_receipt IS NULL RETURNING claim_receipt`, user.ID, rule.Key, rule.Target, claim).Scan(&encoded)
	if err != nil {
		return ClaimReceipt{}, err
	}
	var receipt ClaimReceipt
	err = json.Unmarshal(encoded, &receipt)
	return receipt, err
}
