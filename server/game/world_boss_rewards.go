package game

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (s *Service) registerBossRewards(routes RoomRoutes) {
	routes.ProtectRoom("PUT /v1/rooms/{room}/boss-rewards/{reward}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input passagePlayer
		reward := r.PathValue("reward")
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(reward, 64) || !keys.Valid(input.Character, 64) {
			return postgres.ErrInvalid
		}
		station, err := s.claimBossReward(r.Context(), r.PathValue("room"), user, input.Character, reward)
		return httpjson.OK(w, station, backpack.HTTPError(err))
	})
}

func (s *Service) claimBossReward(ctx context.Context, room string, caller identity.Identity, character, reward string) (exploration.BossRewardStation, error) {
	if s.Exploration == nil {
		return exploration.BossRewardStation{}, postgres.ErrNotFound
	}
	var result exploration.BossRewardStation
	err := s.Exploration.WithMember(room, caller, character, func(seat ExplorationSeat) error {
		place, _, err := s.lootInteraction(seat)
		if err != nil {
			return err
		}
		if place.worldID == "" {
			return postgres.ErrNotFound
		}
		result, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (exploration.BossRewardStation, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return exploration.BossRewardStation{}, err
			}
			writer, err := backpack.LockTx(ctx, tx, caller.ID)
			if err != nil {
				return exploration.BossRewardStation{}, err
			}
			return s.claimBossRewardTx(ctx, tx, writer, place, caller.ID, reward)
		})
		return err
	})
	return result, err
}

func (s *Service) claimBossRewardTx(ctx context.Context, tx *sql.Tx, writer assets.Writer, place lootLocation, account, id string) (exploration.BossRewardStation, error) {
	return exploration.ClaimBossRewardTx(ctx, tx, writer, place.dropScope(), s.stamina, account, id, place.member.Actor,
		func(station exploration.BossRewardStation) error {
			reachable, err := pointReachability(ctx, tx, s.layouts[place.mapKey], place.member)
			if err != nil {
				return err
			}
			if !reachable(place.member.Actor, spatial.Point(station.Position), station.Reward.Radius) {
				return exploration.ErrInteractionOutOfRange
			}
			return nil
		})
}
