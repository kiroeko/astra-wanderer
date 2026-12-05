//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	ExpeditionRuleset = "expedition/v1"
	// Native combat slots also contain outgoing formation characters.
	expeditionGuardCodeBase = netcode.MaxRoomPlayers * combat.FormationSize
)

type expeditionCommand struct {
	playerCommand
	target                               uint32
	playerViewX, playerViewZ, npcX, npcZ int32
	movePercent                          uint32
	attackBonus, defenseBonus            int32
}

type expeditionFrame struct {
	npcCount, npcSteps, count uint32
}

type expeditionNPC struct {
	code, encounterLevel uint32
	fighter              fighterView
}

type expedition struct {
	lib                       *Library
	rate                      uint32
	tick                      netcode.Tick
	layout                    *exploration.Layout
	catalog                   *exploration.CollisionCatalog
	dungeonTiles              []exploration.CollisionTileRequest
	handle                    uintptr
	players                   []netcode.ActorID
	plannedSeats              []netcode.ActorID
	profiles                  []nativePlayerProfile
	activities                []combat.ActivityPolicy
	campaign                  []bool
	projectileGrants          [][]uint32
	rangedDamageBonus         []int32
	projectileDamageBonuses   []map[uint32]int32
	elements                  []combat.AttackElement
	revisions                 []uint32
	fighters                  []fighterView
	applied                   []uint32
	commands                  []expeditionCommand
	firstCommands             [][2]int
	meleeSequences            []uint64
	last                      expeditionFrame
	npcs                      []expeditionNPC
	events                    []arenaEvent
	hits                      map[netcode.ActorID]map[netcode.ActorID]struct{}
	guardEngaged              map[netcode.ActorID]map[netcode.ActorID]struct{}
	rewardSeats               map[netcode.ActorID]netcode.ActorID
	defeatRoster              func(netcode.ActorID) ([]string, bool)
	modifiers                 func(netcode.ActorID, netcode.Tick) combat.CombatModifiers
	projectilePrincipals      map[netcode.ActorID]string
	criticalGuards            map[uint32]struct{}
	guardInstances            map[netcode.ActorID]guardInstance
	guardActivations          guardActivations
	guardRespawns             map[netcode.Tick][]netcode.ActorID
	completedGuards           map[uint32]bool
	guardStage                *combat.GuardStage
	guardStageRevision        uint64
	guardsHeld                bool
	worldRank                 exploration.WorldRank
	encounterStrength         struct{ level, players uint32 }
	worldEncounterStateLoaded bool
	residency                 expeditionResidency
	projectiles               expeditionProjectiles
	canceledCharges           []netcode.WorldEvent
	worldObjects              expeditionWorldObjects
	beaconUnlocks             map[string]time.Time
}

func (lib *Library) NewExpedition(initial []byte) (netcode.World, error) {
	var layout exploration.Layout
	if err := json.Unmarshal(initial, &layout); err != nil {
		return nil, fmt.Errorf("read expedition layout: %w", err)
	}
	return lib.NewExpeditionLayout(&layout)
}

// NewExpeditionLayout binds the live host's shared immutable authored data.
func (lib *Library) NewExpeditionLayout(layout *exploration.Layout) (netcode.World, error) {
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		return nil, err
	}
	e := &expedition{lib: lib, layout: layout, catalog: catalog}
	if layout.Dungeon != nil && !layout.Dungeon.StreamMap {
		if err := catalog.ForEachTile(layout.Bounds, 0, func(tile exploration.CollisionTile) bool {
			e.dungeonTiles = append(e.dungeonTiles, exploration.CollisionTileRequest{Tile: tile, Residency: exploration.ActiveSimulation})
			return true
		}); err != nil {
			return nil, err
		}
	}
	config := netcode.DefaultRoomConfig()
	config.MaxPlayers = layout.Capacity
	config.MaxActors = max(config.MaxActors, layout.Capacity+layout.MinimumGuardSlots())
	budget, err := ExpeditionEventBudget(config.MaxPlayers, config.MaxActors, layout)
	if err != nil {
		return nil, err
	}
	config.MaxEventsPerTick = max(config.MaxEventsPerTick, budget)
	if err := e.ConfigureRoom(config); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *expedition) ConfigureRoom(config netcode.RoomConfig) error {
	if err := config.Validate(); err != nil {
		return err
	}
	budget, err := ExpeditionEventBudget(config.MaxPlayers, config.MaxActors, e.layout)
	if err != nil {
		return err
	}
	return e.configureRuntime(config.MaxPlayers, config.MaxActors-config.MaxPlayers, max(config.MaxEventsPerTick, budget), config.TicksPerSecond)
}

func (e *expedition) configureRuntime(seats, npcCapacity, eventCapacity int, rate uint32) error {
	if minimum := e.layout.MinimumGuardSlots(); npcCapacity < minimum {
		return fmt.Errorf("expedition %q requires at least %d active guard slots", e.layout.Key, minimum)
	}
	if e.handle != 0 && len(e.players) == seats && e.rate == rate {
		if len(e.npcs) == npcCapacity && len(e.events) == eventCapacity {
			return nil
		}
		if e.tick == 0 {
			e.npcs = make([]expeditionNPC, npcCapacity)
			e.events = make([]arenaEvent, eventCapacity)
			return nil
		}
	}
	if e.tick != 0 {
		return errors.New("cannot reconfigure an expedition in progress")
	}
	handle := e.lib.createExpedition(e.layout, rate, seats)
	if handle == 0 {
		return errors.New("cannot load the C++ expedition map")
	}
	e.Close()
	e.handle, e.rate = handle, rate
	if err := e.configureSafeZones(nil); err != nil {
		e.Close()
		return err
	}
	if dungeon := e.layout.Dungeon; dungeon != nil {
		for _, id := range slices.Sorted(maps.Keys(dungeon.GuardProfiles)) {
			profile := encodeNativeProfile(combat.PlayerProfile{Attributes: dungeon.GuardProfiles[id]})
			if e.lib.setExpeditionNPCProfile(handle, expeditionGuardCode(id), &profile) != 0 {
				e.Close()
				return fmt.Errorf("cannot configure dungeon guard %d", id)
			}
		}
		scaled := dungeon.GuardHealthPercent != 0 || dungeon.GuardDamagePercent != 0
		if scaled && e.lib.setEncounterStrength(handle, 1, max(100, dungeon.GuardHealthPercent), max(100, dungeon.GuardDamagePercent)) != 0 {
			e.Close()
			return errors.New("cannot configure authored dungeon guard strength")
		}
	}
	e.players = make([]netcode.ActorID, seats)
	e.plannedSeats = make([]netcode.ActorID, seats)
	e.profiles = make([]nativePlayerProfile, seats)
	e.activities = make([]combat.ActivityPolicy, seats)
	e.campaign = make([]bool, seats)
	e.projectileGrants = make([][]uint32, seats)
	e.rangedDamageBonus = make([]int32, seats)
	e.projectileDamageBonuses = make([]map[uint32]int32, seats)
	e.elements = make([]combat.AttackElement, seats)
	e.revisions = make([]uint32, seats)
	e.fighters = make([]fighterView, seats)
	e.applied = make([]uint32, seats)
	e.commands = make([]expeditionCommand, seats)
	e.firstCommands = make([][2]int, seats)
	e.meleeSequences = make([]uint64, seats)
	e.npcs = make([]expeditionNPC, npcCapacity)
	e.events = make([]arenaEvent, eventCapacity)
	e.last = expeditionFrame{}
	e.residency = expeditionResidency{}
	e.projectiles = newExpeditionProjectiles(seats, e.layout.ProjectileSkills())
	e.worldObjects = expeditionWorldObjects{}
	e.hits = make(map[netcode.ActorID]map[netcode.ActorID]struct{})
	e.guardEngaged = make(map[netcode.ActorID]map[netcode.ActorID]struct{})
	e.criticalGuards = make(map[uint32]struct{}, len(e.layout.CriticalEncounters))
	e.guardInstances = make(map[netcode.ActorID]guardInstance)
	e.guardActivations = newGuardActivations(e.layout)
	e.guardStage, e.guardStageRevision = nil, 0
	e.worldRank = exploration.WorldRank{Revision: 1, Level: 1}
	e.encounterStrength = struct{ level, players uint32 }{}
	if e.layout.TracksGuardDefeats() {
		e.guardRespawns = make(map[netcode.Tick][]netcode.ActorID)
	}
	for _, encounter := range e.layout.CriticalEncounters {
		e.criticalGuards[uint32(encounter.Guard)] = struct{}{}
	}
	return nil
}

func (e *expedition) RecordGrid() netcode.RecordGrid { return e.layout.InterestGrid() }

func (e *expedition) ChunkExists(cell netcode.ChunkID) bool {
	return e.catalog.ChunkExists(cell)
}

func (e *expedition) visibleAt(viewer, other netcode.ActorState) bool {
	return e.RecordGrid().InView(viewer, other.Space, other.X, other.Z)
}

func (e *expedition) SetTickRate(rate uint32) error {
	return e.configureRuntime(len(e.players), len(e.npcs), len(e.events), rate)
}

func (e *expedition) TickRate() uint32 { return e.rate }

func (e *expedition) guardRevision(guard netcode.ActorID) uint32 {
	return e.guardInstances[guard].Revision
}

func (e *expedition) Close() error {
	if e.handle != 0 {
		e.lib.destroyWorld(e.handle)
		e.handle = 0
	}
	return nil
}

func (e *expedition) InitialFrame() (netcode.Frame, error) {
	if e.lib.readExpedition(e.handle, &e.last, e.fighters, e.applied, e.npcs, e.events) != 0 {
		return netcode.Frame{}, errors.New("cannot read the initial expedition state")
	}
	return netcode.Frame{Actors: e.frameActors(), RegionChanges: e.regionSeed(), PendingWorldWork: e.keepsProjectileWork()}, nil
}

func (e *expedition) changeSeat(change netcode.SeatChange) error {
	seat := slices.Index(e.players, change.Actor)
	if change.Join {
		if change.Actor == 0 || seat >= 0 {
			return errors.New("invalid expedition player admission")
		}
		seat = slices.Index(e.players, 0)
	}
	if seat < 0 {
		return errors.New("expedition seat unavailable")
	}
	if !change.Join {
		if e.lib.setExpeditionPlayer(e.handle, seat, nil) != 0 {
			return errors.New("cannot remove the expedition actor")
		}
		e.players[seat] = 0
		e.profiles[seat] = nativePlayerProfile{}
		e.activities[seat] = combat.ActivityPolicy{}
		e.campaign[seat] = false
		e.projectileGrants[seat] = nil
		e.rangedDamageBonus[seat] = 0
		e.projectileDamageBonuses[seat] = nil
		e.elements[seat] = 0
		e.meleeSequences[seat] = 0
		e.projectiles.clearSeat(seat)
		for _, hits := range e.hits {
			delete(hits, change.Actor)
		}
		for _, engaged := range e.guardEngaged {
			delete(engaged, change.Actor)
		}
		return nil
	}
	profile, admission, err := decodePlayerProfile(change.Initial)
	if err != nil {
		return err
	}
	if err := e.layout.ValidateProjectileAdmission(admission.ProjectileActions); err != nil {
		return err
	}
	if err := e.spawn(seat, profile); err != nil {
		return err
	}
	e.projectileGrants[seat] = admission.ProjectileActions
	if admission.Passage != nil {
		if err := e.restoreSeatTransfer(seat, *admission.Passage); err != nil {
			return err
		}
	} else if admission.Health != nil && e.lib.restoreExpeditionPlayer(e.handle, seat, *admission.Health, 0) != 0 {
		return errors.New("cannot restore saved expedition health")
	}
	e.players[seat], e.profiles[seat] = change.Actor, profile
	e.campaign[seat] = admission.Campaign
	if admission.Activity != nil {
		e.activities[seat] = *admission.Activity
	}
	e.rangedDamageBonus[seat] = admission.RangedDamageBonus
	e.projectileDamageBonuses[seat] = admission.ProjectileDamageBonus
	e.elements[seat] = admission.Element
	e.fighters[seat] = fighterView{}
	return nil
}

func (e *expedition) spawn(seat int, profile nativePlayerProfile) error {
	point := e.spawnPoint(seat, profile)
	profile.x, profile.z = point.X, point.Z
	profile.fields |= nativeProfilePosition
	if e.lib.setExpeditionPlayer(e.handle, seat, &profile) != 0 {
		return errors.New("cannot spawn the expedition actor")
	}
	e.revisions[seat]++
	return nil
}

func (e *expedition) Step(input netcode.TickInput, history netcode.History) (netcode.Frame, error) {
	e.tick = input.Tick
	if len(input.InitialWorldData) != 0 {
		if err := e.initializeExpeditionStart(input.InitialWorldData); err != nil {
			return netcode.Frame{}, err
		}
	}
	if input.WorldState != nil {
		if err := e.applyBeaconUnlocks(input.WorldState); err != nil {
			return netcode.Frame{}, err
		}
		completed, err := e.layout.CompletedEncounterGuards(input.WorldState.Data)
		if err != nil {
			return netcode.Frame{}, fmt.Errorf("read completed encounters: %w", err)
		}
		for id := range completed {
			if !e.completedGuards[id] {
				e.residency.unparkGuard(id)
			}
		}
		e.completedGuards = completed
		e.worldEncounterStateLoaded = true
	}
	if err := e.stageGuardAdmissions(input.Seats); err != nil {
		return netcode.Frame{}, err
	}
	signals, err := e.applyGuardResets(&input)
	if err != nil {
		return netcode.Frame{}, err
	}
	e.guardActivations.advance(e.tick, func(id uint32) {
		spawn := e.layout.Guards[id-1]
		cell := e.RecordGrid().ChunkAt(0, spawn.X, spawn.Z)
		if _, loaded := e.residency.simulated[cell]; loaded {
			e.residency.pendingGuards[cell] |= e.guardKind(id)
		}
	})
	regional, err := e.residency.update(e, input)
	if err != nil {
		return netcode.Frame{}, err
	}
	for _, change := range input.Seats {
		if err := e.changeSeat(change); err != nil {
			return netcode.Frame{}, err
		}
	}
	if err := e.resetAbandonedBosses(input.Players); err != nil {
		return netcode.Frame{}, err
	}
	if err := e.prepareEncounters(input.Players); err != nil {
		return netcode.Frame{}, err
	}
	commands := e.commands
	clear(commands)
	if e.modifiers != nil {
		for i, body := range e.players {
			if body != 0 {
				mods := e.modifiers(body, input.Tick)
				commands[i].attackBonus, commands[i].defenseBonus = mods.Attack, mods.Defense
			}
		}
	}
	for _, player := range input.Players {
		seat := slices.Index(e.players, player.Actor)
		if seat < 0 || player.Actor == 0 {
			return netcode.Frame{}, errors.New("unknown expedition player input")
		}
		move := e.activityMovement(seat, player.Move)
		commands[seat].x, commands[seat].z = move.X, move.Z
		commands[seat].movePercent = e.planarChargeMovement(seat)
	}
	applied := make([]bool, len(input.Commands))
	first := e.firstCommands
	clear(first)
	for index, command := range input.Commands {
		seat := slices.Index(e.players, command.Actor)
		if command.Actor == 0 || seat < 0 || len(command.Payload) < roundRevisionBytes ||
			binary.LittleEndian.Uint32(command.Payload) != e.revisions[seat] {
			continue
		}
		switch command.Kind {
		case ArenaMelee:
			attack := &commands[seat]
			if attack.actions&ArenaMelee == 0 && len(command.Payload) == expeditionMeleeBytes && e.aim(history, command, seat, attack) {
				attack.actions |= ArenaMelee
				first[seat][0] = index + 1
			}
		case ArenaAttackBuff:
			if len(command.Payload) == roundRevisionBytes && commands[seat].actions&ArenaAttackBuff == 0 {
				commands[seat].actions |= ArenaAttackBuff
				first[seat][1] = index + 1
			}
		case ArenaRestart:
			previous := e.fighters[seat]
			if e.campaign[seat] || len(command.Payload) != roundRevisionBytes || previous.maxHealth == 0 || previous.health > 0 {
				continue
			}
			if err := e.respawn(seat); err != nil {
				return netcode.Frame{}, err
			}
			commands[seat] = expeditionCommand{}
			first[seat] = [2]int{}
			applied[index] = true
		}
	}
	if e.lib.stepExpedition(e.handle, commands, &e.last, e.fighters, e.applied, e.npcs, e.events) != 0 {
		return netcode.Frame{}, fmt.Errorf("C++ expedition step failed at tick %d", input.Tick)
	}
	for seat, indices := range first {
		for flag, index := range indices {
			if index > 0 {
				applied[index-1] = e.applied[seat]&(1<<flag) != 0
			}
		}
		if melee := indices[0]; melee != 0 && applied[melee-1] {
			e.meleeSequences[seat] = input.Commands[melee-1].Sequence
		}
	}
	var deferred []netcode.Tick
	var canceled []netcode.WorldEvent
	for _, event := range e.events[:e.last.count] {
		if event.kind == ArenaHitEvent && event.value > 0 && e.actorID(event.source) >= ArenaNPC {
			if index := slices.Index(e.players, e.actorID(event.target)); index >= 0 {
				e.cancelPlanarCharges(index, false, &canceled)
			}
		}
	}
	for index, command := range input.Commands {
		if applied[index] || command.Kind != ArenaMelee || command.BufferUntil == 0 || len(command.Payload) != expeditionMeleeBytes {
			continue
		}
		seat := slices.Index(e.players, command.Actor)
		if command.Actor == 0 || seat < 0 || e.fighters[seat].health <= 0 ||
			binary.LittleEndian.Uint32(command.Payload) != e.revisions[seat] {
			continue
		}
		ready := e.fighters[seat].readyTick
		if command.CanDefer(input.Tick, ready) && e.aim(history, command, seat, &expeditionCommand{}) {
			deferCombatCommand(&deferred, len(input.Commands), index, ready)
		}
	}
	projectileRecords, projectileEvents, damaged, err := e.projectiles.step(e, input, applied, &deferred)
	if err != nil {
		return netcode.Frame{}, err
	}
	if damaged && e.lib.readExpedition(e.handle, &e.last, e.fighters, e.applied, e.npcs, e.events) != 0 {
		return netcode.Frame{}, fmt.Errorf("cannot read expedition damage at tick %d", input.Tick)
	}
	for _, guard := range e.npcs[:e.last.npcCount] {
		e.recordGuardEngagement(guard)
	}
	frame, err := e.frame(applied)
	if err != nil {
		return netcode.Frame{}, err
	}
	for seat, fighter := range e.fighters {
		if fighter.impactTick == 0 {
			e.meleeSequences[seat] = 0
		}
	}
	if err := e.resetIdlePlanarGuards(&frame); err != nil {
		return netcode.Frame{}, err
	}
	frame.CommandDeferredUntil = deferred
	frame.SignalResults = signals
	frame.RegionChanges = append(regional, projectileRecords...)
	frame.Events = append(frame.Events, projectileEvents...)
	frame.Events = append(frame.Events, canceled...)
	frame.Events = append(frame.Events, e.canceledCharges...)
	e.canceledCharges = e.canceledCharges[:0]
	return frame, nil
}

func (e *expedition) respawn(seat int) error {
	if e.lib.setExpeditionPlayer(e.handle, seat, nil) != 0 {
		return errors.New("cannot clear the defeated expedition actor")
	}
	profile := e.profiles[seat]
	if e.activities[seat].Bounds != nil {
		profile.x, profile.z = e.fighters[seat].x, e.fighters[seat].z
		profile.fields |= nativeProfilePosition
	} else {
		profile.fields &^= nativeProfilePosition
	}
	e.fighters[seat] = fighterView{}
	return e.spawn(seat, profile)
}

func (e *expedition) aim(history netcode.History, command netcode.Command, seat int, aim *expeditionCommand) bool {
	target := netcode.ActorID(binary.LittleEndian.Uint32(command.Payload[roundRevisionBytes:]))
	if history == nil || target < ArenaNPC || int(target-ArenaNPC) >= len(e.layout.Guards) {
		return false
	}
	if e.completedGuards[uint32(target-ArenaNPC)+1] {
		return false
	}
	player, playerFound := command.ViewedActor(history, command.Actor, nil)
	npc, npcFound := command.ViewedActor(history, target, e.visibleAt)
	if !playerFound || !npcFound || player.MotionRevision != e.revisions[seat] || npc.MotionRevision != e.guardRevision(target) ||
		combat.ReadView(player).GetHealth() <= 0 || combat.ReadView(npc).GetHealth() <= 0 {
		return false
	}
	aim.target = expeditionGuardCode(uint32(target-ArenaNPC) + 1)
	aim.playerViewX, aim.playerViewZ, aim.npcX, aim.npcZ = player.X, player.Z, npc.X, npc.Z
	return true
}

func (e *expedition) actorID(code uint32) netcode.ActorID {
	switch {
	case code == 0 && len(e.players) != 0:
		return e.players[0]
	case code == 1:
		return ArenaNPC
	case code > 1 && code <= uint32(len(e.players)):
		return e.players[code-1]
	case code > expeditionGuardCodeBase:
		return ArenaNPC + netcode.ActorID(code-expeditionGuardCodeBase)
	default:
		return 0
	}
}

func expeditionGuardCode(ordinal uint32) uint32 {
	if ordinal == 1 {
		return 1
	}
	return expeditionGuardCodeBase + ordinal - 1
}

func (e *expedition) keepsProjectileWork() bool {
	return e.layout.Dungeon == nil && len(e.projectiles.flights) != 0
}

func (e *expedition) frame(applied []bool) (netcode.Frame, error) {
	frame := netcode.Frame{Actors: e.frameActors(), CommandApplied: applied, PendingWorldWork: e.keepsProjectileWork()}
	var shot expeditionProjectile
	var impact int
	for _, event := range e.events[:e.last.count] {
		world := netcode.WorldEvent{
			Kind: event.kind, Source: e.actorID(event.source), Target: e.actorID(event.target), Value: event.value,
		}
		finisher := e.rewardSeats[world.Source]
		if finisher == 0 {
			finisher = world.Source
		}
		var detached string
		if event.source == expeditionProjectileSource {
			// Each successful damage call emits one hit followed by an optional defeat.
			if event.kind == ArenaHitEvent && impact < len(e.projectiles.impacts) {
				shot = e.projectiles.impacts[impact]
				impact++
				world.Payload = combat.EncodeHit(shot.element, shot.action)
			} else if event.kind != ArenaDefeatedEvent || shot.Owner == 0 {
				return netcode.Frame{}, errors.New("native projectile event has no matching cast")
			}
			world.Source, finisher = shot.Owner, shot.ownerSeat
			if !e.projectileOwnerPresent(shot) {
				finisher, detached = 0, shot.principal
			}
		} else if world.Source != 0 && world.Source < ArenaNPC {
			if seat := slices.Index(e.players, world.Source); seat >= 0 {
				if world.Kind == ArenaHitEvent {
					world.Payload = combat.EncodeHit(e.elements[seat], 0)
				}
				if seq := e.meleeSequences[seat]; seq != 0 {
					origin := netcode.Command{Actor: world.Source, Sequence: seq}
					switch world.Kind {
					case ArenaWindupEvent:
						world.Origin = origin.PredictionOrigin(0)
					case ArenaHitEvent, ArenaMissedEvent:
						world.Origin = origin.PredictionOrigin(1)
					case ArenaDefeatedEvent:
						world.Origin = origin.PredictionOrigin(2)
					}
				}
			}
		}
		if world.Kind == ArenaDefeatedEvent && world.Target >= ArenaNPC {
			e.markGuardDefeat(world.Target)
		}
		if world.Source != 0 && world.Source < ArenaNPC && world.Target >= ArenaNPC {
			e.trackDefeat(&world, finisher)
			exploration.AttachDetachedFinisher(&world, detached)
		}
		frame.Events = append(frame.Events, world)
	}
	if impact != len(e.projectiles.impacts) {
		return netcode.Frame{}, errors.New("native projectile damage has no matching event")
	}
	return frame, nil
}

func (e *expedition) frameActors() []netcode.ActorState {
	actors := make([]netcode.ActorState, 0, len(e.players)+int(e.last.npcCount))
	for seat, id := range e.players {
		if id != 0 {
			view := &combat.View{RangedDamageBonus: e.rangedDamageBonus[seat], Element: e.elements[seat]}
			for _, action := range e.projectiles.actions {
				if e.projectiles.canUse(action, e.projectileGrants[seat]) {
					state := e.projectiles.states[action][seat]
					view.ProjectileSkills = append(view.ProjectileSkills, &combat.ProjectileSkillView{Action: action,
						ReadyTick: uint64(state.ready), Damage: e.projectileDamage(seat, action)})
					if state.charge.Started != 0 {
						view.Charges = append(view.Charges, state.charge.View(action, e.projectiles.skills[action].Hold, e.tick, e.rate))
					}
				}
			}
			fighter := fighterState(id, e.fighters[seat], e.revisions[seat], 0, e.tick, view)
			fighter.MoveUnitsPerTick = int32(int64(fighter.MoveUnitsPerTick) * int64(e.planarChargeMovement(seat)) / 100)
			if e.layout.Home {
				fighter.Data, fighter.Statuses = nil, nil
			}
			actors = append(actors, fighter)
		}
	}
	for _, npc := range e.npcs[:e.last.npcCount] {
		guard := e.actorID(npc.code)
		view := &combat.View{}
		if e.layout.CanPreviewGuardDrop(guard) {
			view.GuardDropQuantity = uint32(e.layout.GuardRewardAtLevel(*e.layout.Drop, e.guardWorldLevel(npc)).Quantity)
		}
		actors = append(actors, fighterState(guard, npc.fighter, e.guardRevision(guard), 0, e.tick, view))
	}
	return actors
}

func (e *expedition) trackDefeat(event *netcode.WorldEvent, finisher netcode.ActorID) {
	switch event.Kind {
	case ArenaHitEvent:
		if event.Value > 0 && finisher != 0 {
			if e.hits[event.Target] == nil {
				e.hits[event.Target] = make(map[netcode.ActorID]struct{})
			}
			e.hits[event.Target][finisher] = struct{}{}
		}
	case ArenaDefeatedEvent:
		for _, npc := range e.npcs[:e.last.npcCount] {
			if e.actorID(npc.code) == event.Target {
				participants := slices.Sorted(maps.Keys(e.hits[event.Target]))
				*event = exploration.GuardDefeatEvent(*event, exploration.Point{X: npc.fighter.x, Z: npc.fighter.z}, finisher, participants,
					e.guardWorldLevel(npc))
				if e.defeatRoster != nil {
					exploration.CaptureGuardRosters(event, func(actor netcode.ActorID) ([]string, bool) {
						if _, engaged := e.guardEngaged[event.Target][actor]; e.layout.Dungeon == nil && !engaged {
							return nil, true
						}
						return e.defeatRoster(actor)
					})
				}
				break
			}
		}
		delete(e.hits, event.Target)
		delete(e.guardEngaged, event.Target)
	}
}
