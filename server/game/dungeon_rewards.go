package game

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (s *Service) registerDungeonRewards(routes RoomRoutes) {
	routes.ProtectRoom("PUT /v1/rooms/{room}/dungeon-reward", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input passagePlayer
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) {
			return postgres.ErrInvalid
		}
		receipt, err := s.claimDungeonReward(r.Context(), r.PathValue("room"), user, input.Character)
		return httpjson.OK(w, receipt, backpack.HTTPError(err))
	})
}

func (s *Service) claimDungeonReward(ctx context.Context, room string, user identity.Identity, character string) (dungeons.RewardReceipt, error) {
	if s.Exploration == nil {
		return dungeons.RewardReceipt{}, postgres.ErrNotFound
	}
	var receipt dungeons.RewardReceipt
	err := s.Exploration.WithMember(room, user, character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		activity, exists := s.activity(member.Mode)
		if !exists || activity.Dungeon == nil || !member.HasActor || member.Personal {
			return postgres.ErrNotFound
		}
		actor := member.Actor
		claimed, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (dungeons.RewardReceipt, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return dungeons.RewardReceipt{}, err
			}
			writer, err := assets.LockCharacterTx(ctx, tx, character)
			if err != nil {
				return dungeons.RewardReceipt{}, err
			}
			reachable, err := pointReachability(ctx, tx, s.layouts[member.Mode], member)
			if err != nil {
				return dungeons.RewardReceipt{}, err
			}
			return s.claimDungeonRewardTx(ctx, tx, writer, activity, room, seat.AuthorityEpoch(), user.ID, character,
				func(point *dungeons.RewardPoint) bool {
					return reachable(actor, point.Position, point.Radius)
				})
		})
		receipt = claimed
		return err
	})
	return receipt, err
}

// Claim eligibility, seat authority and reach have been checked by the room coordinator.
func (s *Service) claimDungeonRewardTx(ctx context.Context, tx *sql.Tx, writer assets.Writer, activity Activity, room string, epoch uint64,
	account, character string, canUsePoint func(*dungeons.RewardPoint) bool) (dungeons.RewardReceipt, error) {
	return dungeons.ClaimTx(ctx, tx, writer, *activity.Dungeon, s.stamina, activity.Key, room, epoch, account, character, canUsePoint)
}
