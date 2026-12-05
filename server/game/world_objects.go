package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (s *Service) RegisterWorldObjectRoutes(a RoomRoutes) {
	a.ProtectRoom("POST /v1/rooms/{room}/world-objects/{object}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room := r.PathValue("room")
		var input struct {
			Character string `json:"character_id"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		receipt, err := s.activateWorldObject(r.Context(), room, user, input.Character, r.PathValue("object"), r.Header.Get("Idempotency-Key"))
		return httpjson.OK(w, receipt, err)
	})
}

func (s *Service) activateWorldObject(ctx context.Context, room string, caller identity.Identity, character, objectKey, request string) (exploration.MechanismReceipt, error) {
	if !keys.Valid(character, 64) || !keys.Valid(objectKey, 64) || !keys.Valid(request, 96) {
		return exploration.MechanismReceipt{}, postgres.ErrInvalid
	}
	var receipt exploration.MechanismReceipt
	var rewardAccount string
	if s.PersonalWorld == nil {
		return exploration.MechanismReceipt{}, postgres.ErrNotFound
	}
	err := s.PersonalWorld.UpdatePersonalMemberWorld(ctx, room, caller, character, func(tx *sql.Tx,
		world worlds.Snapshot, member RoomObservation, access worlds.MemberAccess) (json.RawMessage, error) {
		layout := s.layouts[member.Mode]
		if layout == nil {
			return nil, postgres.ErrNotFound
		}
		object, found := layout.WorldObject(objectKey)
		if !found {
			return nil, postgres.ErrNotFound
		}
		if object.QuestOnly || !object.AllowsInteraction(member.Owner == caller.ID, access.CanEdit) {
			return nil, identity.ErrForbidden
		}
		prior, err := exploration.ReadMechanismReceipt(ctx, tx, world.ID, character, request)
		if err != nil {
			return nil, err
		}
		if prior.ID != "" {
			if prior.MapKey != layout.Key || prior.ObjectKey != object.Key {
				return nil, postgres.ErrConflict
			}
			receipt = prior
			return nil, nil
		}
		if !member.HasActor || !layout.CanActivate(object, member.Actor) {
			return nil, exploration.ErrInteractionOutOfRange
		}
		geometry, err := readPointInteraction(ctx, tx, layout, member, false)
		if err != nil {
			return nil, err
		}
		if !geometry.pathClear(member.Actor, object.SpatialPoint()) {
			return nil, exploration.ErrInteractionOutOfRange
		}
		receipt, err = exploration.ActivateMechanismTx(ctx, tx, world, layout.Key, object.Key, character, request)
		if err != nil {
			return nil, err
		}
		occurredAt := time.Now().UTC()
		if object.PlayerXP > 0 {
			rewardAccount = caller.ID
			if object.RewardTo == exploration.ObjectRewardOwner {
				rewardAccount = member.Owner
			}
		}
		if err := s.awardPlayerExperience(ctx, tx, rewardAccount, "object/"+receipt.ID, object.PlayerXP); err != nil {
			return nil, err
		}
		return world.Data, s.objectives.RecordTx(ctx, tx, objectives.Event{Kind: objectives.WorldObject, Map: layout.Key, Source: object.Key,
			Key: receipt.ID, At: occurredAt, Account: caller.ID})
	})
	if err != nil {
		return exploration.MechanismReceipt{}, err
	}
	if rewardAccount != "" {
		s.publishWorldCombatRank(ctx, rewardAccount)
	}
	return receipt, nil
}
