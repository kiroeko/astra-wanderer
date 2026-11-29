package game

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

var errInteractionOutOfRange = &backend.HTTPError{
	Status: http.StatusConflict, Code: "interaction_out_of_range",
	Message: "exploration interaction is unavailable at the current position",
}

func (s *Service) lootInteraction(room, account, character string) (lootLocation, netcode.ActorState, netcode.RecordGrid, error) {
	var place lootLocation
	var actor netcode.ActorState
	var grid netcode.RecordGrid
	// Authorize against the completed tick before starting the independent
	// player-private inventory transaction outside the admission lock.
	err := s.Rooms.WithMember(room, account, character, func(member backend.MemberRoom) error {
		if !member.HasActor {
			return backend.ErrForbidden
		}
		layout := s.Layouts[member.Room.Mode]
		if layout == nil {
			return backend.ErrNotFound
		}
		place = lootLocation{room: room, mapKey: layout.Key, localLive: s.Rooms.LocalRoomActive}
		actor, grid = member.Actor, layout.InterestGrid()
		return nil
	})
	return place, actor, grid, err
}

func (s *Service) explorationStatus(ctx context.Context, room, account, character string) (ExplorationStatus, error) {
	place, actor, grid, err := s.lootInteraction(room, account, character)
	if err != nil {
		return ExplorationStatus{}, err
	}
	profile, err := s.Store.Character(ctx, account, character)
	if err != nil {
		return ExplorationStatus{}, err
	}
	return s.nearbyLoot(ctx, place, profile, actor, grid)
}

func (s *Service) collect(ctx context.Context, room, account, character, drop string) (PickupReceipt, error) {
	place, actor, grid, err := s.lootInteraction(room, account, character)
	if err != nil {
		return PickupReceipt{}, err
	}
	return s.pickUp(ctx, place, account, character, drop, actor, grid)
}

func (s *Service) traverse(ctx context.Context, from string, caller backend.Identity, character, key, request string) (admission.Grant, error) {
	return s.Rooms.Transfer(ctx, from, caller, character, key, request, func(member backend.MemberRoom) (backend.LinkedTransfer, error) {
		if !member.HasActor {
			return backend.LinkedTransfer{}, backend.ErrForbidden
		}
		layout := s.Layouts[member.Room.Mode]
		if layout == nil {
			return backend.LinkedTransfer{}, backend.ErrNotFound
		}
		portal, found := layout.Portal(key)
		if !found {
			return backend.LinkedTransfer{}, backend.ErrNotFound
		}
		if !layout.CanEnter(portal, member.Actor) {
			return backend.LinkedTransfer{}, errInteractionOutOfRange
		}
		return backend.LinkedTransfer{Mode: portal.Destination, PrepareAdmission: func(data []byte) ([]byte, error) {
			var profile combat.PlayerProfile
			if err := json.Unmarshal(data, &profile); err != nil {
				return nil, err
			}
			profile.Spawn = &portal.Arrival
			return json.Marshal(profile)
		}}, nil
	})
}
