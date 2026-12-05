package game

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

var errInteractionOutOfRange = &httpapi.HTTPError{
	Status: http.StatusConflict, Code: "interaction_out_of_range",
	Message: "exploration interaction is unavailable at the current position",
}

func (s *Service) lootInteraction(seat ExplorationSeat) (lootLocation, netcode.RecordGrid, error) {
	member := seat.Observation()
	if !member.HasActor {
		return lootLocation{}, netcode.RecordGrid{}, identity.ErrForbidden
	}
	layout := s.layouts[member.Mode]
	if layout == nil {
		return lootLocation{}, netcode.RecordGrid{}, postgres.ErrNotFound
	}
	place := lootLocation{room: member.ID, mapKey: layout.Key, epoch: seat.AuthorityEpoch(), member: member, seat: seat}
	if member.Personal {
		place.worldID = member.WorldID
	}
	return place, layout.InterestGrid(), nil
}

func (s *Service) explorationStatus(ctx context.Context, room string, caller identity.Identity, character string) (ExplorationStatus, error) {
	var place lootLocation
	var grid netcode.RecordGrid
	err := s.Exploration.WithMember(room, caller, character, func(member ExplorationSeat) error {
		var err error
		place, grid, err = s.lootInteraction(member)
		return err
	})
	if err != nil {
		return ExplorationStatus{}, err
	}
	if place.worldID != "" {
		if err := place.seat.CheckPersonal(ctx); err != nil {
			return ExplorationStatus{}, err
		}
	}
	profile, err := characters.ReadOwned(ctx, s.Store.DB(), caller.ID, character)
	if err != nil {
		return ExplorationStatus{}, err
	}
	if rule := s.dungeonRule(place.mapKey); rule != nil {
		progress, err := readProgress(profile)
		if err != nil {
			return ExplorationStatus{}, err
		}
		status := ExplorationStatus{Progress: progress, Drops: []Loot{}, Nodes: []CollectionNodeView{},
			DungeonRun: dungeonRunFromActor(place.member.Actor)}
		if rule.Reward != nil && status.DungeonRun != nil && status.DungeonRun.Phase == combat.DungeonCleared {
			status.Dungeon, err = readDungeonCompletion(ctx, s.Store.DB(), place.room, place.mapKey, place.epoch, profile.ID)
		}
		return status, err
	}
	status, err := s.nearbyLoot(ctx, place, profile, place.member.Actor, grid)
	if err == nil && place.worldID != "" {
		status.Nodes, err = s.nearbyCollections(ctx, place, profile)
	}
	if err == nil && place.worldID != "" && s.layouts[place.mapKey].Home {
		status.Home, err = s.readHomeDecorations(ctx, place, profile)
	}
	if err == nil && place.worldID != "" && len(s.layouts[place.mapKey].BossRewards) != 0 {
		status.BossRewards, err = s.nearbyBossRewards(ctx, place, caller.ID, grid)
	}
	layout := s.layouts[place.mapKey]
	if err == nil && place.worldID != "" && len(layout.RevivalPoints) != 0 {
		saved, err := worlds.ReadPersonal(ctx, s.Store.DB(), place.worldID)
		if err != nil {
			return status, err
		}
		unlocks, err := exploration.ReadRevivalUnlocks(saved.Data)
		if err != nil {
			return status, err
		}
		for _, point := range layout.RevivalPoints {
			if !point.Hidden && point.Unlocked(unlocks[layout.Key]) {
				status.UnlockedRevivalPoints = append(status.UnlockedRevivalPoints, point.Key)
			}
		}
	}
	return status, err
}

func withinExplorationHeightView(layout *exploration.Layout, actor netcode.ActorState, point spatial.Point) bool {
	return layout == nil || layout.Spatial == nil || layout.Spatial.Network.Includes(
		spatial.Point{X: actor.X, Y: actor.Y, Z: actor.Z}, point)
}

func (s *Service) collect(ctx context.Context, room string, caller identity.Identity, character, drop string) (PickupReceipt, error) {
	var place lootLocation
	err := s.Exploration.WithMember(room, caller, character, func(member ExplorationSeat) error {
		var err error
		place, _, err = s.lootInteraction(member)
		return err
	})
	if err != nil {
		return PickupReceipt{}, err
	}
	return s.pickUp(ctx, place, drop)
}

func (s *Service) traverse(ctx context.Context, from string, caller identity.Identity, character, key, request string) (admission.Grant, error) {
	return s.Passages.Transfer(ctx, from, caller, character, key, request, func(member RoomObservation) (admission.LinkedTransfer, error) {
		if !member.HasActor {
			return admission.LinkedTransfer{}, identity.ErrForbidden
		}
		layout := s.layouts[member.Mode]
		if layout == nil {
			return admission.LinkedTransfer{}, postgres.ErrNotFound
		}
		portal, found := layout.Portal(key)
		if !found {
			return admission.LinkedTransfer{}, postgres.ErrNotFound
		}
		if !layout.CanEnter(portal, member.Actor) {
			return admission.LinkedTransfer{}, errInteractionOutOfRange
		}
		reachable, err := interactionReachability(ctx, s.Store.DB(), layout, member)
		if err != nil {
			return admission.LinkedTransfer{}, err
		}
		if !reachable(member.Actor, portal.SpatialPoint()) {
			return admission.LinkedTransfer{}, errInteractionOutOfRange
		}
		return admission.LinkedTransfer{Mode: portal.Destination, PrepareAdmission: func(actor netcode.ActorState, transfer, data []byte) ([]byte, error) {
			if !layout.CanEnter(portal, actor) || !reachable(actor, portal.SpatialPoint()) {
				return nil, errInteractionOutOfRange
			}
			var vitals combat.FormationPassage
			if err := json.Unmarshal(transfer, &vitals); err != nil {
				return nil, err
			}
			if err := vitals.Validate(); err != nil || vitals.Health != combat.ReadView(actor).GetHealth() {
				return nil, postgres.ErrConflict
			}
			var profile combat.PlayerProfile
			if err := json.Unmarshal(data, &profile); err != nil {
				return nil, err
			}
			profile.Spawn, profile.SpawnY = &portal.Arrival, portal.ArrivalHeight
			if profile.WorldBossEntry == combat.ResetWorldBossesOnEntry {
				profile.WorldBossEntry = combat.ResetWorldBossesWithoutWitness
			}
			profile.Passage = &vitals.PassageCombat
			if vitals.Formation != nil {
				if err := vitals.Formation.Validate(); err != nil || vitals.Formation.Active != combat.ReadView(actor).GetCharacterId() {
					return nil, postgres.ErrConflict
				}
				profile.Formation = vitals.Formation
			}
			return json.Marshal(profile)
		}}, nil
	})
}
