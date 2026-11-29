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

func (s *Service) lootInteraction(member backend.MemberRoom) (lootLocation, netcode.RecordGrid, error) {
	if !member.HasActor {
		return lootLocation{}, netcode.RecordGrid{}, backend.ErrForbidden
	}
	layout := s.Layouts[member.Room.Mode]
	if layout == nil {
		return lootLocation{}, netcode.RecordGrid{}, backend.ErrNotFound
	}
	place := lootLocation{room: member.Room.ID, mapKey: layout.Key, member: member, localLive: s.Rooms.LocalRoomActive}
	if member.Room.Personal {
		place.worldID = member.Room.WorldID
	}
	return place, layout.InterestGrid(), nil
}

func (s *Service) explorationStatus(ctx context.Context, room string, caller backend.Identity, character string) (ExplorationStatus, error) {
	var place lootLocation
	var grid netcode.RecordGrid
	err := s.Rooms.WithMember(room, caller.ID, character, func(member backend.MemberRoom) error {
		var err error
		place, grid, err = s.lootInteraction(member)
		return err
	})
	if err != nil {
		return ExplorationStatus{}, err
	}
	if place.worldID != "" {
		if err := s.Rooms.CheckPersonalMember(ctx, place.member, caller, character); err != nil {
			return ExplorationStatus{}, err
		}
	}
	profile, err := s.Store.Character(ctx, caller.ID, character)
	if err != nil {
		return ExplorationStatus{}, err
	}
	status, err := s.nearbyLoot(ctx, place, profile, place.member.Actor, grid)
	if err == nil && place.worldID != "" {
		status.Nodes, err = s.nearbyCollections(ctx, place, character)
	}
	return status, err
}

func (s *Service) collect(ctx context.Context, room string, caller backend.Identity, character, drop string) (PickupReceipt, error) {
	var place lootLocation
	var grid netcode.RecordGrid
	var receipt PickupReceipt
	err := s.Rooms.WithMember(room, caller.ID, character, func(member backend.MemberRoom) error {
		var err error
		place, grid, err = s.lootInteraction(member)
		if err != nil || place.worldID == "" {
			return err
		}
		// Keep this completed actor bound to the same visit through settlement.
		receipt, err = s.pickUp(ctx, place, caller, character, drop, member.Actor, grid)
		return err
	})
	if err != nil || place.worldID != "" {
		return receipt, err
	}
	return s.pickUp(ctx, place, caller, character, drop, place.member.Actor, grid)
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
		reachable, err := s.interactionReachability(ctx, layout, member)
		if err != nil {
			return backend.LinkedTransfer{}, err
		}
		if !reachable(member.Actor, portal.Position) {
			return backend.LinkedTransfer{}, errInteractionOutOfRange
		}
		return backend.LinkedTransfer{Mode: portal.Destination, PrepareAdmission: func(actor netcode.ActorState, transfer, data []byte) ([]byte, error) {
			if !layout.CanEnter(portal, actor) || !reachable(actor, portal.Position) {
				return nil, errInteractionOutOfRange
			}
			var vitals combat.PassageCombat
			if err := json.Unmarshal(transfer, &vitals); err != nil {
				return nil, err
			}
			if err := vitals.Validate(); err != nil || vitals.Health != combat.ReadView(actor).GetHealth() {
				return nil, backend.ErrConflict
			}
			var profile combat.PlayerProfile
			if err := json.Unmarshal(data, &profile); err != nil {
				return nil, err
			}
			profile.Spawn = &portal.Arrival
			profile.Passage = &vitals
			return json.Marshal(profile)
		}}, nil
	})
}
