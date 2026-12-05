package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type WorldObjectReceipt struct {
	ID        string `json:"id"`
	WorldID   string `json:"world_id"`
	MapKey    string `json:"map_key"`
	ObjectKey string `json:"object_key"`
	Active    bool   `json:"active"`
	Revision  uint64 `json:"revision"`
}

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

func (s *Service) activateWorldObject(ctx context.Context, room string, caller identity.Identity, character, objectKey, request string) (WorldObjectReceipt, error) {
	if !keys.Valid(character, 64) || !keys.Valid(objectKey, 64) || !keys.Valid(request, 96) {
		return WorldObjectReceipt{}, postgres.ErrInvalid
	}
	var receipt WorldObjectReceipt
	var rewardAccount string
	if s.PersonalWorld == nil {
		return WorldObjectReceipt{}, postgres.ErrNotFound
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
		prior, err := previousWorldObjectAction(ctx, tx, world.ID, character, request)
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
			return nil, errInteractionOutOfRange
		}
		reachable, err := interactionReachability(ctx, tx, layout, member)
		if err != nil {
			return nil, err
		}
		if !reachable(member.Actor, object.SpatialPoint()) {
			return nil, errInteractionOutOfRange
		}
		data, changed, err := exploration.ActivateWorldObject(world.Data, layout.Key, object.Key)
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, postgres.ErrConflict
		}
		revision, err := world.NextRevision()
		if err != nil {
			return nil, worlds.StateError(err)
		}
		receipt = WorldObjectReceipt{ID: rand.Text(), WorldID: world.ID, MapKey: layout.Key, ObjectKey: object.Key,
			Active: true, Revision: revision}
		_, err = tx.ExecContext(ctx, `INSERT INTO expedition_object_actions
			(id, world_id, character_id, request_id, map_key, object_key, revision)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			receipt.ID, world.ID, character, request, layout.Key, object.Key, receipt.Revision)
		if err != nil {
			return nil, err
		}
		if object.PlayerXP > 0 {
			rewardAccount = caller.ID
			if object.RewardTo == exploration.ObjectRewardOwner {
				rewardAccount = member.Owner
			}
		}
		if err := s.awardPlayerExperience(ctx, tx, rewardAccount, "object/"+receipt.ID, object.PlayerXP); err != nil {
			return nil, err
		}
		return data, s.objectives.record(ctx, tx, objectiveEvent{Kind: objectiveWorldObject, Map: layout.Key, Source: object.Key,
			Key: receipt.ID, At: time.Now().UTC(), Account: caller.ID})
	})
	if err != nil {
		return WorldObjectReceipt{}, err
	}
	if rewardAccount != "" {
		s.publishWorldCombatRank(ctx, rewardAccount)
	}
	return receipt, nil
}

func previousWorldObjectAction(ctx context.Context, tx *sql.Tx, world, character, request string) (WorldObjectReceipt, error) {
	receipt := WorldObjectReceipt{WorldID: world, Active: true}
	err := tx.QueryRowContext(ctx, `SELECT id, map_key, object_key, revision FROM expedition_object_actions
		WHERE world_id = $1 AND character_id = $2 AND request_id = $3`, world, character, request).
		Scan(&receipt.ID, &receipt.MapKey, &receipt.ObjectKey, &receipt.Revision)
	if postgres.IsMissing(err) {
		return WorldObjectReceipt{}, nil
	}
	return receipt, err
}
