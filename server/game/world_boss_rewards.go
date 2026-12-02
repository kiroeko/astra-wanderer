package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var errBossRewardExpired = &httpapi.HTTPError{Status: http.StatusGone, Code: "boss_reward_expired",
	Message: "the time to exchange this boss reward has expired"}

type BossRewardStation struct {
	ID        string                     `json:"id"`
	Position  netcode.SpatialPosition    `json:"position"`
	Space     uint32                     `json:"space"`
	ExpiresAt time.Time                  `json:"expires_at"`
	Reward    exploration.BossRewardRule `json:"reward"`
	ClaimedAt *time.Time                 `json:"claimed_at,omitempty"`
	Delivery  *assets.Delivery           `json:"delivery,omitempty"`
}

func stageBossRewards(ctx context.Context, tx *sql.Tx, rewards exploration.GuardRewards) error {
	for _, boss := range rewards.Bosses {
		if boss.Guard == 0 || !boss.Reward.Valid() || len(boss.Characters) == 0 {
			return postgres.ErrInvalid
		}
		rule, err := json.Marshal(boss.Reward)
		if err != nil {
			return err
		}
		id := rewards.DefeatKey(boss.Guard)
		_, err = tx.ExecContext(ctx, `WITH station AS (
			INSERT INTO world_boss_rewards (id,world_id,map_key,room_id,room_epoch,x,y,z,space_id,expires_at,reward)
			SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11 WHERE $10::timestamptz>clock_timestamp()
			ON CONFLICT (id) DO NOTHING RETURNING id
		)
		INSERT INTO world_boss_reward_claims (reward_id,account_id)
		SELECT DISTINCT station.id,s.account_id FROM station CROSS JOIN characters c
		JOIN player_saves s ON s.account_id=c.account_id JOIN accounts a ON a.id=s.account_id
		WHERE c.id=ANY($12::varchar[]) AND a.deletion_requested_at IS NULL`,
			id, rewards.WorldID, rewards.MapKey, rewards.Room, epochKey(rewards.Epoch),
			boss.Position.X, boss.Position.Y, boss.Position.Z, boss.Space,
			rewards.OccurredAt.Add(exploration.BossRewardLifetime).Truncate(time.Microsecond), rule, boss.Characters)
		if err != nil {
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
	WHERE b.room_id=$1 AND b.world_id=$2 AND b.map_key=$3 AND b.room_epoch=$4 AND c.account_id=$5`

func (s *Service) nearbyBossRewards(ctx context.Context, place lootLocation, account string, grid netcode.RecordGrid) ([]BossRewardStation, error) {
	actor := place.member.Actor
	minX, minZ, maxX, maxZ := grid.ViewBounds(actor)
	rows, err := s.Store.DB().QueryContext(ctx, bossStationQuery+` AND b.space_id=$6 AND b.expires_at>clock_timestamp()
		AND b.x BETWEEN $7 AND $8 AND b.z BETWEEN $9 AND $10 ORDER BY b.expires_at,b.id`,
		place.room, place.worldID, place.mapKey, epochKey(place.epoch), account, actor.Space, minX, maxX, minZ, maxZ)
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
		if !withinExplorationHeightView(s.layouts[place.mapKey], actor,
			spatial.Point{X: station.Position.X, Y: station.Position.Y, Z: station.Position.Z}) {
			continue
		}
		stations = append(stations, station)
	}
	return stations, rows.Err()
}

func (s *Service) registerBossRewards(routes RoomRoutes) {
	routes.ProtectRoom("PUT /v1/rooms/{room}/boss-rewards/{reward}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input passagePlayer
		reward := r.PathValue("reward")
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(reward, 64) || !keys.Valid(input.Character, 64) {
			return postgres.ErrInvalid
		}
		station, err := s.claimBossReward(r.Context(), r.PathValue("room"), user, input.Character, reward)
		return httpjson.OK(w, station, inventoryError(err))
	})
}

func (s *Service) claimBossReward(ctx context.Context, room string, caller identity.Identity, character, reward string) (BossRewardStation, error) {
	if s.Exploration == nil {
		return BossRewardStation{}, postgres.ErrNotFound
	}
	var result BossRewardStation
	err := s.Exploration.WithMember(room, caller, character, func(seat ExplorationSeat) error {
		place, _, err := s.lootInteraction(seat)
		if err != nil {
			return err
		}
		if place.worldID == "" {
			return postgres.ErrNotFound
		}
		reachable, err := s.dungeonPointReach(ctx, s.layouts[place.mapKey], place.member)
		if err != nil {
			return err
		}
		result, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (BossRewardStation, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return BossRewardStation{}, err
			}
			writer, err := lockPlayerBackpack(ctx, tx, caller.ID)
			if err != nil {
				return BossRewardStation{}, err
			}
			return s.claimBossRewardTx(ctx, tx, writer, place, caller.ID, reward, func(station BossRewardStation) bool {
				actor := place.member.Actor
				return actor.Space == station.Space && reachable(actor,
					spatial.Point{X: station.Position.X, Y: station.Position.Y, Z: station.Position.Z}, station.Reward.Radius)
			})
		})
		return err
	})
	return result, err
}

func (s *Service) claimBossRewardTx(ctx context.Context, tx *sql.Tx, writer assets.Writer, place lootLocation, account, id string,
	reachable func(BossRewardStation) bool) (BossRewardStation, error) {
	// Hold the parent before the claim so pruning cannot remove a receipt
	// that commits concurrently with expiry.
	var locked string
	err := tx.QueryRowContext(ctx, "SELECT id FROM world_boss_rewards WHERE id=$1 AND room_id=$2 FOR SHARE", id, place.room).Scan(&locked)
	if postgres.IsMissing(err) {
		return BossRewardStation{}, postgres.ErrNotFound
	}
	if err != nil {
		return BossRewardStation{}, err
	}
	station, err := scanBossStation(tx.QueryRowContext(ctx, bossStationQuery+" AND b.id=$6 FOR UPDATE OF c",
		place.room, place.worldID, place.mapKey, epochKey(place.epoch), account, id))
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
		return BossRewardStation{}, errBossRewardExpired
	}
	if !reachable(station) {
		return BossRewardStation{}, errInteractionOutOfRange
	}
	if err := s.stamina.spend(ctx, tx, account, station.Reward.StaminaCost); err != nil {
		return BossRewardStation{}, err
	}
	items := make([]assets.ItemStack, 0, len(station.Reward.Items))
	for _, item := range station.Reward.Items {
		items = append(items, assets.ItemStack{Key: item.Item, Quantity: item.Quantity})
	}
	delivery, err := writer.DeliverReward(ctx, assets.GoldCurrency, "boss-reward", id, nil, items)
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
	return station, err
}

func (s *Service) pruneBossRewards(ctx context.Context) error {
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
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
