package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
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
	a.ProtectRoom("POST /v1/rooms/{room}/world-objects/{object}", func(w http.ResponseWriter, r *http.Request, user backend.Identity) error {
		room := r.PathValue("room")
		var input struct {
			Character string `json:"character_id"`
		}
		if err := backend.ReadJSON(w, r, &input); err != nil {
			return err
		}
		receipt, err := s.activateWorldObject(r.Context(), room, user, input.Character, r.PathValue("object"), r.Header.Get("Idempotency-Key"))
		return backend.Respond(w, receipt, err)
	})
}

func (s *Service) activateWorldObject(ctx context.Context, room string, caller backend.Identity, character, objectKey, request string) (WorldObjectReceipt, error) {
	if !backend.ValidKey(character, 64) || !backend.ValidKey(objectKey, 64) || !backend.ValidKey(request, 96) {
		return WorldObjectReceipt{}, backend.ErrInvalid
	}
	var receipt WorldObjectReceipt
	err := s.EditableWorld.UpdateEditableMemberWorld(ctx, room, caller, character, func(tx *sql.Tx, world worlds.Snapshot, member backend.MemberRoom) (json.RawMessage, error) {
		layout := s.layouts[member.Room.Mode]
		if layout == nil {
			return nil, backend.ErrNotFound
		}
		object, found := layout.WorldObject(objectKey)
		if !found {
			return nil, backend.ErrNotFound
		}
		catalog, err := layout.CollisionCatalog()
		if err != nil {
			return nil, err
		}
		prior, err := previousWorldObjectAction(ctx, tx, world.ID, character, request)
		if err != nil {
			return nil, err
		}
		if prior.ID != "" {
			if prior.MapKey != layout.Key || prior.ObjectKey != object.Key {
				return nil, backend.ErrConflict
			}
			receipt = prior
			return nil, nil
		}
		if !member.HasActor || !layout.CanActivate(object, member.Actor) {
			return nil, errInteractionOutOfRange
		}
		var opened map[string]bool
		if catalog.HasPuzzleDoors() {
			if opened, err = exploration.OpenMechanisms(world.Data, layout.Key); err != nil {
				return nil, err
			}
		}
		if !catalog.InteractionSegmentClear(exploration.Point{X: member.Actor.X, Z: member.Actor.Z}, object.Position, opened) {
			return nil, errInteractionOutOfRange
		}
		data, changed, err := exploration.ActivateWorldObject(world.Data, layout.Key, object.Key)
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, backend.ErrConflict
		}
		revision, err := world.NextRevision()
		if err != nil {
			return nil, backend.WorldStateError(err)
		}
		receipt = WorldObjectReceipt{ID: rand.Text(), WorldID: world.ID, MapKey: layout.Key, ObjectKey: object.Key,
			Active: true, Revision: revision}
		_, err = tx.ExecContext(ctx, `INSERT INTO expedition_object_actions
			(id, world_id, character_id, request_id, map_key, object_key, revision)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			receipt.ID, world.ID, character, request, layout.Key, object.Key, receipt.Revision)
		return data, err
	})
	if err != nil {
		return WorldObjectReceipt{}, err
	}
	return receipt, nil
}

func previousWorldObjectAction(ctx context.Context, tx *sql.Tx, world, character, request string) (WorldObjectReceipt, error) {
	receipt := WorldObjectReceipt{WorldID: world, Active: true}
	err := tx.QueryRowContext(ctx, `SELECT id, map_key, object_key, revision FROM expedition_object_actions
		WHERE world_id = $1 AND character_id = $2 AND request_id = $3`, world, character, request).
		Scan(&receipt.ID, &receipt.MapKey, &receipt.ObjectKey, &receipt.Revision)
	if backend.IsMissing(err) {
		return WorldObjectReceipt{}, nil
	}
	return receipt, err
}
