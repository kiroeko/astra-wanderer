package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

const (
	achievementInProgress = "in_progress"
	achievementClaimable  = "claimable"
	achievementClaimed    = "claimed"
)

var (
	errAchievementLocked = &httpapi.HTTPError{Status: http.StatusConflict, Code: "achievement_not_unlocked",
		Message: "complete the achievement before claiming its reward"}
	errAchievementCapacity = &httpapi.HTTPError{Status: http.StatusConflict, Code: "achievement_inventory_full",
		Message: "make room for the achievement reward in the backpack"}
)

type AchievementClaimReceipt struct {
	Key       string             `json:"key"`
	Reward    []assets.ItemStack `json:"reward"`
	ClaimedAt time.Time          `json:"claimed_at"`
}

func validAchievementReward(reward []assets.ItemStack) bool {
	if len(reward) == 0 || len(reward) > 16 {
		return false
	}
	seen := make(map[string]bool, len(reward))
	for _, item := range reward {
		if seen[item.Key] || !assets.ValidBundle(nil, item) {
			return false
		}
		seen[item.Key] = true
	}
	return true
}

type objectiveView struct {
	ObjectiveDefinition
	Count       int        `json:"count"`
	Active      bool       `json:"active"`
	Status      string     `json:"status,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	ClaimedAt   *time.Time `json:"claimed_at,omitempty"`
}

func (s *Service) registerPlayerObjectives(routes PlayerRoutes) {
	routes.Protect("GET /v1/player-save/objectives", s.listPlayerObjectives)
	routes.Protect("GET /v1/player-save/achievements", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		views, err := s.playerObjectiveViews(r.Context(), user.ID, true)
		return httpjson.OK(w, views, err)
	})
	routes.Protect("POST /v1/player-save/achievements/{achievement}/claim", s.claimAchievement)
}

func (s *Service) listPlayerObjectives(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	views, err := s.playerObjectiveViews(r.Context(), user.ID, false)
	return httpjson.OK(w, views, err)
}

func (s *Service) playerObjectiveViews(ctx context.Context, account string, achievementsOnly bool) ([]objectiveView, error) {
	rules := s.objectives
	if achievementsOnly {
		rules = slices.DeleteFunc(slices.Clone(rules), func(rule ObjectiveDefinition) bool { return rule.Kind != objectiveAchievement })
	}
	views := make([]objectiveView, 0, len(rules))
	if len(rules) == 0 {
		return views, nil
	}
	db := s.Store.DB()
	facts, err := s.readObjectiveFacts(ctx, db, account, rules)
	if err != nil {
		return nil, err
	}
	tallies, err := readObjectiveTallies(ctx, db, account)
	if err != nil {
		return nil, err
	}
	progress := make(map[string]objectiveTally, len(tallies))
	for _, tally := range tallies {
		progress[tally.Key] = tally
	}
	now := time.Now()
	for _, rule := range rules {
		tally := progress[rule.Key]
		view := objectiveView{ObjectiveDefinition: rule, Count: rule.progress(tally, facts),
			Active: rule.active(now), CompletedAt: tally.CompletedAt}
		if rule.Kind == objectiveAchievement {
			switch {
			case tally.Claim != nil:
				view.Status, view.ClaimedAt, view.Reward = achievementClaimed, &tally.Claim.ClaimedAt, tally.Claim.Reward
			case view.Count >= rule.Target:
				view.Status = achievementClaimable
			default:
				view.Status = achievementInProgress
			}
		}
		views = append(views, view)
	}
	return views, nil
}

func readObjectiveTally(ctx context.Context, db worldStateReader, account, key string) (objectiveTally, error) {
	tally, err := scanObjective(db.QueryRowContext(ctx, `SELECT `+objectiveColumns+`
		FROM player_objective_progress WHERE account_id=$1 AND objective_key=$2`, account, key))
	if postgres.IsMissing(err) {
		return objectiveTally{}, nil
	}
	return tally, err
}

func (s *Service) objectiveCompleted(ctx context.Context, db objectiveReader, account string, rule ObjectiveDefinition, tally objectiveTally) (bool, error) {
	if tally.CompletedAt != nil {
		return true, nil
	}
	facts, err := s.readObjectiveFacts(ctx, db, account, objectiveCatalog{rule})
	return rule.progress(tally, facts) >= rule.Target, err
}

func (s *Service) claimAchievement(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	key := r.PathValue("achievement")
	if !keys.Valid(key, 64) {
		return postgres.ErrInvalid
	}
	ctx := r.Context()
	receipt, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (AchievementClaimReceipt, error) {
		return s.claimAchievementTx(ctx, tx, user, key)
	})
	if errors.Is(err, assets.ErrInventoryLimit) {
		return errAchievementCapacity
	}
	return httpjson.OK(w, receipt, err)
}

func (s *Service) claimAchievementTx(ctx context.Context, tx *sql.Tx, user identity.Identity, key string) (AchievementClaimReceipt, error) {
	if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
		return AchievementClaimReceipt{}, err
	}
	if err := identity.LockGameSession(ctx, tx, user); err != nil {
		return AchievementClaimReceipt{}, err
	}
	tally, err := readObjectiveTally(ctx, tx, user.ID, key)
	if err != nil {
		return AchievementClaimReceipt{}, err
	}
	if tally.Claim != nil {
		return *tally.Claim, nil
	}
	rule, found := s.objectives.find(key)
	if !found || rule.Kind != objectiveAchievement {
		return AchievementClaimReceipt{}, postgres.ErrNotFound
	}
	earned, err := s.objectiveCompleted(ctx, tx, user.ID, rule, tally)
	if err != nil {
		return AchievementClaimReceipt{}, err
	}
	if !earned {
		return AchievementClaimReceipt{}, errAchievementLocked
	}
	backpack, err := lockPlayerBackpack(ctx, tx, user.ID)
	if err != nil {
		return AchievementClaimReceipt{}, err
	}
	for _, item := range rule.Reward {
		ledgerKey := fmt.Sprintf("%s/%s", rule.Key, item.Key)
		if err := backpack.CreditReward(ctx, assets.GoldCurrency, "achievement", ledgerKey, nil, item); err != nil {
			return AchievementClaimReceipt{}, err
		}
	}
	reward, err := json.Marshal(rule.Reward)
	if err != nil {
		return AchievementClaimReceipt{}, err
	}
	var encoded []byte
	err = tx.QueryRowContext(ctx, `INSERT INTO player_objective_progress AS p (account_id,objective_key,progress,completed_at,claim_receipt)
		SELECT $1,$2::varchar,$3,claimed_at,jsonb_build_object('key',$2::varchar,'reward',$4::jsonb,'claimed_at',claimed_at)
		FROM (SELECT statement_timestamp() AS claimed_at) AS claim
		ON CONFLICT (account_id,objective_key) DO UPDATE SET progress=EXCLUDED.progress,
		completed_at=COALESCE(p.completed_at,EXCLUDED.completed_at),claim_receipt=EXCLUDED.claim_receipt
		WHERE p.claim_receipt IS NULL RETURNING claim_receipt`, user.ID, rule.Key, rule.Target, reward).Scan(&encoded)
	if err != nil {
		return AchievementClaimReceipt{}, err
	}
	var receipt AchievementClaimReceipt
	err = json.Unmarshal(encoded, &receipt)
	return receipt, err
}
