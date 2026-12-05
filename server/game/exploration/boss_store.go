package exploration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	rewardexchange "github.com/kiroeko/astra-wanderer/server/game/rewards"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

var ErrBossRewardExpired = &httpapi.HTTPError{Status: http.StatusGone, Code: "boss_reward_expired",
	Message: "the time to exchange this boss reward has expired"}
var ErrBossRewardCost = &httpapi.HTTPError{Status: http.StatusConflict, Code: "boss_reward_cost_missing",
	Message: "the account lacks the required items or currency"}

type BossRewardStation struct {
	ID        string                  `json:"id"`
	Position  netcode.SpatialPosition `json:"position"`
	Space     uint32                  `json:"space"`
	ExpiresAt time.Time               `json:"expires_at"`
	Reward    BossRewardRule          `json:"reward"`
	ClaimedAt *time.Time              `json:"claimed_at,omitempty"`
	Delivery  *assets.Delivery        `json:"delivery,omitempty"`
}

func RecordBossRewardsTx(ctx context.Context, tx *sql.Tx, rewards GuardRewards) error {
	for _, boss := range rewards.Bosses {
		if boss.Guard == 0 || !boss.Reward.Valid() || !keys.Valid(boss.Spawn, 64) {
			return postgres.ErrInvalid
		}
		rule, err := json.Marshal(boss.Reward)
		if err != nil {
			return err
		}
		id := rewards.DefeatKey(boss.Guard)
		var station string
		err = tx.QueryRowContext(ctx, `INSERT INTO world_boss_rewards (id,world_id,map_key,room_id,room_epoch,x,y,z,space_id,expires_at,reward)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,clock_timestamp(),$10) ON CONFLICT (id) DO NOTHING RETURNING id`,
			id, rewards.WorldID, rewards.MapKey, rewards.Room, fmt.Sprintf("%016x", rewards.Epoch),
			boss.Position.X, boss.Position.Y, boss.Position.Z, boss.Space, rule).Scan(&station)
		if postgres.IsMissing(err) {
			continue
		}
		if err != nil {
			return err
		}
		roster, err := tx.ExecContext(ctx, `INSERT INTO world_boss_reward_claims (reward_id,account_id)
			SELECT DISTINCT $1,s.account_id FROM characters c JOIN player_saves s ON s.account_id=c.account_id
			JOIN accounts a ON a.id=s.account_id WHERE c.id=ANY($2::varchar[]) AND a.deletion_requested_at IS NULL`, station, boss.Characters)
		if err != nil {
			return err
		}
		eligible, err := roster.RowsAffected()
		if err != nil {
			return err
		}
		// Anchor the window to opening the station, including delayed delivery.
		// An empty roster closes at once and still gets the post-fight delay.
		opened, closesAt, err := rewardexchange.ClaimWindowTx(ctx, tx, BossRewardLifetime, time.Time{}, time.Time{})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE world_boss_rewards SET expires_at=$2 WHERE id=$1`, station, closesAt); err != nil {
			return err
		}
		if eligible == 0 {
			closesAt = opened
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO exploration_guard_refreshes AS spawn
			(world_id,map_key,spawn_key,defeated_at,ready_at,boss_reward_id,boss_defeat_room,boss_defeat_tick,boss_ordinal)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT (world_id,map_key,spawn_key) DO UPDATE SET
			defeated_at=EXCLUDED.defeated_at,ready_at=EXCLUDED.ready_at,boss_reward_id=EXCLUDED.boss_reward_id,
			boss_defeat_room=EXCLUDED.boss_defeat_room,boss_defeat_tick=EXCLUDED.boss_defeat_tick,boss_ordinal=EXCLUDED.boss_ordinal
			WHERE spawn.defeated_at < EXCLUDED.defeated_at`, rewards.WorldID, rewards.MapKey, boss.Spawn,
			rewards.OccurredAt, closesAt.Add(BossRespawnDelay), id, rewards.Room, rewards.Tick, boss.Reward.Guard); err != nil {
			return err
		}
	}
	return nil
}

func scanBossStation(scanner interface{ Scan(...any) error }) (BossRewardStation, error) {
	var station BossRewardStation
	var rule, delivery []byte
	err := scanner.Scan(&station.ID, &station.Position.X, &station.Position.Y, &station.Position.Z, &station.Space,
		&station.ExpiresAt, &rule, &station.ClaimedAt, &delivery)
	if err != nil {
		return BossRewardStation{}, err
	}
	if err := json.Unmarshal(rule, &station.Reward); err != nil {
		return BossRewardStation{}, err
	}
	if !station.Reward.Valid() {
		return BossRewardStation{}, postgres.ErrInvalid
	}
	if delivery != nil {
		if err := json.Unmarshal(delivery, &station.Delivery); err != nil {
			return BossRewardStation{}, err
		}
	}
	return station, nil
}

const bossStationQuery = `SELECT b.id,b.x,b.y,b.z,b.space_id,b.expires_at,b.reward,c.claimed_at,c.delivery
	FROM world_boss_rewards b JOIN world_boss_reward_claims c ON c.reward_id=b.id
	WHERE b.world_id=$1 AND b.map_key=$2 AND c.account_id=$3`

func VisibleBossRewards(ctx context.Context, db lootReader, scope LootScope, layout *Layout, account string, actor netcode.ActorState, grid netcode.RecordGrid) ([]BossRewardStation, error) {
	minX, minZ, maxX, maxZ := grid.ViewBounds(actor)
	rows, err := db.QueryContext(ctx, bossStationQuery+` AND b.space_id=$4 AND b.expires_at>clock_timestamp() AND c.claimed_at IS NULL
		AND b.x BETWEEN $5 AND $6 AND b.z BETWEEN $7 AND $8 ORDER BY b.expires_at,b.id`,
		scope.World, scope.Map, account, actor.Space, minX, maxX, minZ, maxZ)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stations []BossRewardStation
	for rows.Next() {
		station, err := scanBossStation(rows)
		if err != nil {
			return nil, err
		}
		if !layout.InHeightView(actor,
			spatial.Point{X: station.Position.X, Y: station.Position.Y, Z: station.Position.Z}) {
			continue
		}
		stations = append(stations, station)
	}
	return stations, rows.Err()
}

func ClaimBossRewardTx(ctx context.Context, tx *sql.Tx, writer assets.Writer, scope LootScope, staminaRules stamina.Rules,
	account, id string, actor netcode.ActorState, checkInteraction func(BossRewardStation) error) (BossRewardStation, error) {
	// Serialize a station's claims so exactly one claimant can close it early.
	var locked string
	err := tx.QueryRowContext(ctx, "SELECT id FROM world_boss_rewards WHERE id=$1 AND world_id=$2 AND map_key=$3 FOR UPDATE",
		id, scope.World, scope.Map).Scan(&locked)
	if postgres.IsMissing(err) {
		return BossRewardStation{}, postgres.ErrNotFound
	}
	if err != nil {
		return BossRewardStation{}, err
	}
	station, err := scanBossStation(tx.QueryRowContext(ctx, bossStationQuery+" AND b.id=$4 FOR UPDATE OF c",
		scope.World, scope.Map, account, id))
	if postgres.IsMissing(err) {
		return BossRewardStation{}, postgres.ErrNotFound
	}
	if err != nil || station.ClaimedAt != nil {
		return station, err
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return BossRewardStation{}, err
	}
	if !now.Before(station.ExpiresAt) {
		return BossRewardStation{}, ErrBossRewardExpired
	}
	if actor.Space != station.Space || !spatial.Point(station.Position).Near(spatial.Point{X: actor.X, Y: actor.Y, Z: actor.Z}, station.Reward.Radius) {
		return BossRewardStation{}, ErrInteractionOutOfRange
	}
	if err := checkInteraction(station); err != nil {
		return BossRewardStation{}, err
	}
	items := make([]assets.ItemStack, 0, len(station.Reward.Items))
	for _, item := range station.Reward.Items {
		items = append(items, assets.ItemStack{Key: item.Item, Quantity: item.Quantity})
	}
	exchange := rewardexchange.Exchange{Source: "boss", Receipt: id, Stamina: station.Reward.StaminaCost, Items: items}
	if cost := station.Reward.Cost; cost != nil {
		exchange.Cost = rewardexchange.Cost{Currencies: cost.Currencies, Item: cost.Item}
	}
	delivery, err := rewardexchange.RedeemTx(ctx, tx, writer, staminaRules, account, exchange)
	if errors.Is(err, rewardexchange.ErrCostUnavailable) {
		return BossRewardStation{}, ErrBossRewardCost
	}
	if err != nil {
		return BossRewardStation{}, err
	}
	station.Delivery = &delivery
	raw, err := json.Marshal(delivery)
	if err != nil {
		return BossRewardStation{}, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE world_boss_reward_claims SET claimed_at=clock_timestamp(),delivery=$3::jsonb
		WHERE reward_id=$1 AND account_id=$2 RETURNING claimed_at`, id, account, raw).Scan(&station.ClaimedAt)
	if err != nil {
		return BossRewardStation{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE exploration_guard_refreshes SET ready_at=LEAST(ready_at,$4)
		WHERE world_id=$1 AND map_key=$2 AND boss_reward_id=$3
		AND NOT EXISTS (SELECT 1 FROM world_boss_reward_claims WHERE reward_id=$3 AND claimed_at IS NULL)`,
		scope.World, scope.Map, id, station.ClaimedAt.Add(BossRespawnDelay))
	return station, err
}

func PruneBossRewards(ctx context.Context, db *sql.DB) error {
	_, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		const noClaims = `NOT EXISTS (SELECT 1 FROM world_boss_reward_claims c WHERE c.reward_id=b.id AND c.claimed_at IS NOT NULL)`
		rows, err := tx.QueryContext(ctx, `SELECT id FROM world_boss_rewards b
			WHERE expires_at<=statement_timestamp() AND `+noClaims+` ORDER BY expires_at,id LIMIT 4096 FOR UPDATE SKIP LOCKED`)
		if err != nil {
			return struct{}{}, err
		}
		defer rows.Close()
		var expired []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return struct{}{}, err
			}
			expired = append(expired, id)
		}
		if err := rows.Err(); err != nil || len(expired) == 0 {
			return struct{}{}, err
		}
		// Recheck after locking the stations. A claim can commit after the
		// first statement's snapshot and before it obtains the parent lock.
		_, err = tx.ExecContext(ctx, `DELETE FROM world_boss_rewards b WHERE id=ANY($1::varchar[]) AND `+noClaims, expired)
		return struct{}{}, err
	})
	return err
}
