//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func validDungeonDecisionID(value string) bool {
	if len(value) != hex.EncodedLen(sha256.Size) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (w *formationExpedition) applyDungeonRetry(input netcode.TickInput, translated *netcode.TickInput,
	payload []byte, restart *netcode.Frame) (bool, error) {
	var decision combat.DungeonRetryDecision
	state := w.dungeon
	if state == nil || json.Unmarshal(payload, &decision) != nil || decision.Attempt == 0 ||
		!validDungeonDecisionID(decision.ID) {
		return false, nil
	}
	if decision.Attempt+1 == state.Attempt && decision.ID == state.LastRetry {
		return true, nil
	}
	if state.Phase != combat.DungeonFailed || state.Attempt != decision.Attempt ||
		state.Attempt > uint32(w.layout.DungeonRetries) || len(w.forms) == 0 {
		return false, nil
	}
	// The live seats and room clock keep their identity. Only the challenge
	// runtime restarts. Keep room subscriptions to the unchanged static map.
	for _, player := range input.Players {
		if w.forms[player.Actor] == nil {
			return false, nil
		}
	}
	previous := w.expedition
	next := &expedition{lib: previous.lib, layout: previous.layout, catalog: previous.catalog}
	if err := next.configureRuntime(len(previous.players), len(previous.npcs), len(previous.events), previous.rate); err != nil {
		return false, err
	}
	w.expedition = next
	defer previous.Close()
	next.nativeOrigin = input.Tick - 1
	next.guardGeneration = previous.guardGeneration + 1
	next.residency.watched = maps.Clone(previous.residency.watched)
	next.residency.pendingPortals = maps.Clone(previous.residency.pendingPortals)
	next.residency.publishedPortals = maps.Clone(previous.residency.publishedPortals)
	next.projectiles.nextID = previous.projectiles.nextID
	for _, flight := range previous.projectiles.flights {
		restart.RegionChanges = append(restart.RegionChanges,
			netcode.RegionChange{Record: projectile.RecordKey(flight.ID), Remove: true})
	}
	translated.Seats = translated.Seats[:0]
	for _, id := range slices.Sorted(maps.Keys(w.forms)) {
		form := w.forms[id]
		form.LastCombat, form.Recovery = 0, nil
		for _, fighter := range form.Fighters {
			fighter.Actor, fighter.ExitAfter, fighter.ParkedAt = 0, 0, 0
			fighter.Revival, fighter.SelfRevived, fighter.NextRevival = nil, false, 0
			fighter.Profile.Health, fighter.Profile.Passage = nil, nil
		}
		if err := w.joinBody(translated, form.Fighters[form.Active], nil, form.Activity); err != nil {
			return false, err
		}
	}
	*state = dungeonCombatState{Defeated: make(map[uint32]struct{}), Phase: combat.DungeonFighting,
		Attempt: state.Attempt + 1, LastRetry: decision.ID}
	restart.Events = append(restart.Events, netcode.WorldEvent{Kind: combat.DungeonRetriedEvent, ServerData: payload,
		Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{}}})
	return true, nil
}
