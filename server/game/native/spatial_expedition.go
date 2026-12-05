//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	SpatialExpeditionRuleset            = "spatial-expedition/v1"
	spatialGuardBase                    = combat.FirstGuardActor
	vaultKey                     uint8  = 1
	vaultClaimed                 uint8  = 2
	noBlockedVault                      = -1
	SpatialProtectionDeniedEvent uint32 = 5
	spatialHitsPerNotice                = 32
)

type spatialSeat struct {
	Position             spatial.Point
	Space                uint32 `json:",omitempty"`
	DefaultFighter       spatialFighter
	DefaultMotion        uint32 `json:",omitempty"`
	DefaultProfile       combat.PlayerProfile
	Formation            *spatialFormation      `json:",omitempty"`
	Activity             *combat.ActivityPolicy `json:",omitempty"`
	Vaults               map[uint32]uint8
	LandingTick          netcode.Tick `json:",omitempty"`
	NextProtectionSample netcode.Tick `json:",omitempty"`
	CampaignPrincipal    string       `json:",omitempty"`
	LastBeacon           string       `json:",omitempty"`
	Revival              revivalClock `json:",omitzero"`
	bossEntry            combat.WorldBossEntry
}

type protectionDenial struct {
	Map         string        `json:"map"`
	MapRevision string        `json:"map_revision"`
	Reason      string        `json:"reason"`
	Vault       int           `json:"vault"`
	Before      spatial.Point `json:"before"`
	After       spatial.Point `json:"after"`
	Proposed    spatial.Point `json:"proposed"`
}

type spatialState struct {
	Revision           string
	Tick               netcode.Tick
	Seats              map[netcode.ActorID]*spatialSeat
	NextFighter        netcode.ActorID
	Dungeon            *dungeonCombatState `json:",omitempty"`
	GuardStage         *combat.GuardStage  `json:",omitempty"`
	GuardStageRevision uint64              `json:",omitempty"`
	// Unchanged guards use the authored health. Defeated guards stay defeated
	// after their chunk dormancy and after a room checkpoint is restored.
	GuardHealth       map[uint32]int32
	WorldRank         exploration.WorldRank
	GuardEncounters   map[uint32]spatialGuardEncounter `json:",omitempty"`
	GuardFocus        map[uint32]spatialGuardFocus     `json:",omitempty"`
	GuardPositions    map[uint32]spatial.Point         `json:",omitempty"`
	GuardMotion       map[uint32]uint32                `json:",omitempty"`
	GuardEngaged      map[uint32][]netcode.ActorID     `json:",omitempty"`
	GuardContributors map[uint32][]netcode.ActorID     `json:",omitempty"`
	GuardCooldowns    map[uint32]netcode.Tick          `json:",omitempty"`
	GuardActivations  guardActivations                 `json:",omitzero"`
	GuardUntil        map[uint32]netcode.Tick
	GuardReady        map[uint32]netcode.Tick `json:",omitempty"`
	Resident          map[uint32]spatialResident
	NextShot          uint64                    `json:",omitempty"`
	Flights           []spatialFlight           `json:",omitempty"`
	Mechanisms        *expeditionMechanismImage `json:",omitempty"`
	MechanismCells    []netcode.ChunkID         `json:",omitempty"`
	BeaconUnlocks     map[string]time.Time      `json:",omitempty"`
}

type spatialGuardEncounter struct {
	Level     uint32
	MaxHealth int32
	Damage    int32
}

type spatialExpedition struct {
	lib    *Library
	layout *exploration.Layout
	mapDef *spatial.Definition
	config netcode.RoomConfig
	state  spatialState

	regions, vaults, targets, areas, prewarm, projectileBlockers octree
	meleeBlockers                                                octree
	doors                                                        octree
	doorValues                                                   []exploration.WorldObject
	worldObjects                                                 expeditionWorldObjects
	doorScratch                                                  []uint32
	guards                                                       []spatial.Guard
	guardCombat                                                  []spatial.GuardStrike
	guardAggro                                                   []spatial.GuardAggro
	guardRegion                                                  []uint32
	regionGuards                                                 [][]uint32
	regionSpaces                                                 []uint32
	links                                                        []spatialPrewarm
	attacks                                                      map[uint32]spatial.Attack
	rangedActions                                                []uint32
	active                                                       map[uint32]struct{}
	warmActors                                                   map[uint32]netcode.ActorState
	wanted                                                       map[uint32]bool
	wantedGuards                                                 map[uint32]struct{}
	scratch                                                      []uint32
	connectedPlayers                                             uint32
}

func SpatialExpeditionActions(layout *exploration.Layout) []netcode.ActionRegistration {
	actions := make([]netcode.ActionRegistration, 0, len(layout.Spatial.Attacks)+len(layout.RangedSkills)+1)
	for _, attack := range layout.Spatial.Attacks {
		actions = append(actions, netcode.ActionRegistration{Kind: attack.Kind, Name: attack.Name,
			PayloadBytes: actionPayloads(1, attack.Hold), BufferTime: attackBufferTime})
	}
	for _, action := range slices.Sorted(maps.Keys(layout.RangedSkills)) {
		actions = append(actions, netcode.ActionRegistration{Kind: action, Name: layout.RangedSkills[action].Key,
			PayloadBytes: actionPayloads(spatialProjectileCastBytes, layout.RangedSkills[action].Hold), BufferTime: attackBufferTime})
	}
	return append(actions, netcode.ActionRegistration{Kind: spatial.InspectVaultAction, Name: "inspect-vault", PayloadBytes: []int{4}})
}

func (lib *Library) NewSpatialExpedition(layout *exploration.Layout, initial []byte) (netcode.World, error) {
	if layout == nil {
		layout = new(exploration.Layout)
		if err := json.Unmarshal(initial, layout); err != nil {
			return nil, err
		}
	}
	def := layout.Spatial
	if def == nil {
		return nil, errors.New("missing spatial layout")
	}
	if !validDungeonScenario(layout) {
		return nil, errors.New("invalid spatial dungeon scenario")
	}
	compiled := *layout
	if err := compiled.PrepareSpatial(); err != nil {
		return nil, err
	}
	layout = &compiled
	simulation := &def.Simulation
	w := &spatialExpedition{lib: lib, layout: layout, mapDef: def,
		attacks: make(map[uint32]spatial.Attack, len(def.Attacks)), config: netcode.DefaultRoomConfig(),
		rangedActions: slices.Sorted(maps.Keys(layout.RangedSkills)),
		active:        make(map[uint32]struct{}), wanted: make(map[uint32]bool),
		wantedGuards: make(map[uint32]struct{}), warmActors: make(map[uint32]netcode.ActorState),
		regionGuards: make([][]uint32, len(simulation.Regions)), regionSpaces: make([]uint32, len(simulation.Regions))}
	w.config.MaxPlayers = layout.Capacity
	w.config.MaxActors = max(w.config.MaxActors, SpatialExpeditionBodies(layout.Capacity, layout)+layout.MinimumGuardSlots())
	w.config.MaxEventsPerTick = max(w.config.MaxEventsPerTick, SpatialExpeditionEventBudget(layout.Capacity, w.config.MaxActors, layout))
	w.state = spatialState{Revision: def.Revision(), Seats: make(map[netcode.ActorID]*spatialSeat), NextFighter: firstFormationActor,
		WorldRank:   exploration.WorldRank{Revision: 1, Level: 1},
		GuardHealth: make(map[uint32]int32), GuardUntil: make(map[uint32]netcode.Tick), Resident: make(map[uint32]spatialResident),
		GuardActivations: newGuardActivations(layout)}
	w.state.Dungeon = newDungeonCombat(layout.Dungeon, w.config.TicksPerSecond)
	if w.state.Dungeon != nil || layout.SpatialCampaign {
		w.state.GuardReady = make(map[uint32]netcode.Tick)
	}
	for _, attack := range def.Attacks {
		w.attacks[attack.Kind] = attack
	}
	spaces := make(map[string]uint32, len(simulation.Areas))
	areas := make([]octreeEntry, len(simulation.Areas))
	for i, area := range simulation.Areas {
		spaces[area.ID] = uint32(i + 1)
		areas[i] = octreeEntry{area.Bounds, uint32(i)}
	}
	regionIDs := make(map[string]uint32, len(simulation.Regions))
	regions := make([]octreeEntry, len(simulation.Regions))
	var targets []octreeEntry
	for i, region := range simulation.Regions {
		regionIDs[region.ID] = uint32(i)
		w.regionSpaces[i] = spaces[region.Area]
		regions[i] = octreeEntry{region.Bounds, uint32(i)}
		for _, guard := range region.Guards {
			id := uint32(len(w.guards))
			strike := spatialGuardTuning(layout, id, &guard)
			aggro := spatialGuardAggro(guard, strike, def.Body)
			w.guardCombat = append(w.guardCombat, strike)
			w.guardAggro = append(w.guardAggro, aggro)
			w.guards = append(w.guards, guard)
			w.guardRegion = append(w.guardRegion, uint32(i))
			w.regionGuards[i] = append(w.regionGuards[i], id)
			bounds := def.Body.Bounds(guard.Position)
			if aggro.MoveSpeed > 0 {
				bounds = bounds.Expand(aggro.LeashRadius, 0, aggro.LeashRadius).Intersection(def.Bounds)
			}
			targets = append(targets, octreeEntry{bounds, id})
		}
	}
	triggers := make([]octreeEntry, len(simulation.PrewarmLinks))
	w.links = make([]spatialPrewarm, len(triggers))
	for i, link := range simulation.PrewarmLinks {
		triggers[i] = octreeEntry{link.Trigger, uint32(i)}
		linked := make([]uint32, len(link.Targets))
		for j, name := range link.Targets {
			linked[j] = regionIDs[name]
		}
		w.links[i] = spatialPrewarm{space: spaces[link.FromArea], targets: linked}
	}
	vaults := make([]octreeEntry, len(def.Vaults))
	for i, vault := range def.Vaults {
		vaults[i] = octreeEntry{vault.Volume, uint32(i)}
	}
	blockers := make([]octreeEntry, len(def.ProjectileBlockers))
	for i, box := range def.ProjectileBlockers {
		blockers[i] = octreeEntry{box, uint32(i)}
	}
	meleeBlockers := make([]octreeEntry, len(def.MeleeBlockers))
	for i, box := range def.MeleeBlockers {
		meleeBlockers[i] = octreeEntry{box, uint32(i)}
	}
	var doors []octreeEntry
	for _, object := range layout.WorldObjects {
		if object.OpensVolume != nil {
			doors = append(doors, octreeEntry{*object.OpensVolume, uint32(len(w.doorValues))})
			w.doorValues = append(w.doorValues, object)
		}
	}
	for _, index := range []struct {
		tree    *octree
		entries []octreeEntry
	}{{&w.regions, regions}, {&w.vaults, vaults}, {&w.targets, targets}, {&w.areas, areas}, {&w.prewarm, triggers},
		{&w.projectileBlockers, blockers}, {&w.meleeBlockers, meleeBlockers}, {&w.doors, doors}} {
		tree, err := lib.openOctree(def.Bounds, index.entries)
		if err != nil {
			_ = w.Close()
			return nil, err
		}
		*index.tree = tree
	}
	return w, nil
}

func (w *spatialExpedition) ConfigureRoom(config netcode.RoomConfig) error {
	if err := config.Validate(); err != nil {
		return err
	}
	if config.MaxActors-SpatialExpeditionBodies(config.MaxPlayers, w.layout) < w.layout.MinimumGuardSlots() ||
		config.MaxEventsPerTick < SpatialExpeditionEventBudget(config.MaxPlayers, config.MaxActors, w.layout) {
		return errors.New("spatial room cannot fit its player bodies, guards or events")
	}
	if err := w.layout.CheckSpatialProjectileCapacity(config.MaxPlayers); err != nil {
		return err
	}
	w.config = config
	if w.state.Dungeon.preparing() {
		w.state.Dungeon.Deadline = netcode.Tick(w.layout.Dungeon.LoadSeconds) * netcode.Tick(config.TicksPerSecond)
	}
	return nil
}

func (w *spatialExpedition) TickRate() uint32 { return w.config.TicksPerSecond }

func (w *spatialExpedition) RecordGrid() netcode.RecordGrid { return w.layout.InterestGrid() }

func (w *spatialExpedition) Close() error {
	w.targets.close()
	w.areas.close()
	w.prewarm.close()
	w.projectileBlockers.close()
	w.meleeBlockers.close()
	w.doors.close()
	w.vaults.close()
	w.regions.close()
	return nil
}

func (w *spatialExpedition) InitialFrame() (netcode.Frame, error) {
	changes, err := w.layout.PortalRecords()
	if err != nil {
		return netcode.Frame{}, err
	}
	for _, mechanism := range w.worldObjects.resident {
		changes = mechanism.binder.AppendRegionSeed(changes)
	}
	for _, flight := range w.state.Flights {
		changes = append(changes, flight.region())
	}
	return netcode.Frame{Actors: w.actors(), RegionChanges: changes, PendingWorldWork: w.keepsProjectileWork()}, nil
}

func (w *spatialExpedition) join(change netcode.SeatChange) error {
	if _, exists := w.state.Seats[change.Actor]; change.Actor == 0 || change.Actor >= firstFormationActor || exists ||
		len(w.state.Seats) >= w.config.MaxPlayers {
		return errors.New("invalid spatial seat admission")
	}
	var profile combat.PlayerProfile
	if len(change.Initial) != 0 {
		if err := json.Unmarshal(change.Initial, &profile); err != nil {
			return err
		}
	}
	if err := profile.Validate(); err != nil {
		return err
	}
	if !w.validSpatialActivity(profile.Activity) {
		return netcode.ErrInvalidAdmission
	}
	seat := &spatialSeat{Position: w.mapDef.Camp, Activity: profile.Activity, CampaignPrincipal: profile.CampaignPrincipal,
		bossEntry: profile.WorldBossEntry}
	if w.layout.UsesSpatialFormation() {
		if profile.Formation == nil || w.state.NextFighter >= spatialGuardBase {
			return errors.New("spatial campaign admission requires a formation and an available body identity")
		}
		if err := w.validateFormationProjectiles(*profile.Formation); err != nil {
			return err
		}
		seat.Formation = w.createFormation(profile.Formation, w.state.Tick)
	} else {
		if err := w.layout.RangedSkills.ValidateFighterActions(profile.ProjectileActions); err != nil {
			return err
		}
		seat.DefaultProfile = profile
		seat.DefaultFighter = w.newSpatialFighter(profile, change.Actor)
	}
	if profile.Spawn != nil {
		point := spatial.Point{X: profile.Spawn.X, Y: profile.SpawnY, Z: profile.Spawn.Z}
		// A fresh session has no keys. Validate an old location against the
		// current map and permissions before placing the character there.
		if seat.allowsActivity(point) && w.allowsPosition(point, point, seat) {
			seat.Position = point
		}
	}
	if !seat.allowsActivity(seat.Position) {
		return netcode.ErrInvalidAdmission
	}
	if policy := seat.Activity; policy != nil && policy.GuardStage != nil {
		w.setSpatialGuardStage(policy.GuardStage, policy.Revision)
	}
	seat.Space = w.spaceAt(seat.Position)
	w.state.Seats[change.Actor] = seat
	return nil
}

func (w *spatialExpedition) allowsPosition(from, to spatial.Point, seat *spatialSeat) bool {
	allowed, _ := w.positionVerdict(from, to, seat, w.worldObjects.active)
	return allowed
}

func (w *spatialExpedition) positionVerdict(from, to spatial.Point, seat *spatialSeat, opened map[string]bool) (allowed bool, blockedVault int) {
	if !w.mapDef.ValidPosition(to) {
		return false, noBlockedVault
	}
	body := w.mapDef.Body
	w.scratch = w.vaults.query(body.Bounds(from).Union(body.Bounds(to)), w.scratch)
	for _, index := range w.scratch {
		if (seat.Vaults[index]&vaultKey) == 0 && w.lib.cylinderCrosses(from, to, body, w.mapDef.Vaults[index].Volume) {
			return false, int(index)
		}
	}
	return !w.crossesSpatialDoor(from, to, body, opened), noBlockedVault
}

func (w *spatialExpedition) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	w.state.Tick = input.Tick
	if err := w.applySpatialBeaconUnlocks(input.WorldState); err != nil {
		return netcode.Frame{}, err
	}
	mechanisms, _, err := w.worldObjects.applyState(w.layout, nil, input.WorldState)
	if err != nil {
		return netcode.Frame{}, err
	}
	if len(input.InitialWorldData) != 0 {
		rank, cooldowns, err := w.layout.DecodeRoomStart(input.InitialWorldData, w.config.TicksPerSecond)
		if err != nil || input.Tick != 1 {
			return netcode.Frame{}, netcode.ErrInvalidWorldState
		}
		w.state.WorldRank = rank
		for _, cooldown := range cooldowns {
			if cooldown.Activation != nil {
				w.state.GuardActivations.schedule(cooldown, input.Tick, w.config.TicksPerSecond)
				continue
			}
			if cooldown.Ticks == exploration.GuardPermanentlyDefeated {
				w.startGuardCooldown(cooldown.Spawn-1, ^netcode.Tick(0))
				continue
			}
			w.startGuardCooldown(cooldown.Spawn-1, netcode.Tick(cooldown.Ticks))
		}
	}
	dungeon := w.state.Dungeon
	wasReturning := dungeon != nil && dungeon.Phase == combat.DungeonReturning
	var bossEntries []worldBossEntry
	for _, change := range input.Seats {
		if change.Join {
			if err := w.join(change); err != nil {
				return netcode.Frame{}, err
			}
			if seat := w.state.Seats[change.Actor]; seat.bossEntry != combat.KeepWorldBosses {
				bossEntries = append(bossEntries, worldBossEntry{change.Actor, seat.bossEntry})
				seat.bossEntry = combat.KeepWorldBosses
			}
		} else {
			delete(w.state.Seats, change.Actor)
			w.removeGuardContributor(change.Actor)
		}
	}
	if w.layout.UsesSpatialFormation() {
		for _, id := range slices.Sorted(maps.Keys(w.state.Seats)) {
			w.advanceFormation(w.state.Seats[id])
		}
	}
	results := w.applySpatialSignals(input)
	bossResets := w.applyBossEntry(bossEntries, input.Players)
	w.state.GuardActivations.advance(input.Tick, nil)
	started := dungeon.prepare(w.layout.Dungeon, input, w.config.MaxPlayers, w.config.TicksPerSecond,
		func(id netcode.ActorID) bool { return w.state.Seats[id] != nil })
	fighting := dungeon == nil || dungeon.Phase == combat.DungeonFighting
	clear(w.wanted)
	clear(w.wantedGuards)
	var denial protectionDenial
	var deniedActor netcode.ActorID
	w.connectedPlayers = 0
	for _, player := range input.Players {
		seat := w.state.Seats[player.Actor]
		if seat == nil || !player.Observing || dungeon.frozen() {
			continue
		}
		w.connectedPlayers++
		previous := seat.Position
		if player.Position != nil && player.ObservedSnapshot >= seat.LandingTick && seat.fighter().Health > 0 && seat.Revival.Accident == "" &&
			(seat.Formation == nil || !seat.Formation.Growth.Held(input.Tick)) {
			point := spatial.Point{X: player.Position.X, Y: player.Position.Y, Z: player.Position.Z}
			if point != previous && seat.allowsActivity(point) {
				allowed, vault := w.positionVerdict(previous, point, seat, w.worldObjects.active)
				switch {
				case allowed:
					seat.Position = point
					if space := w.spaceAt(point); space != seat.Space {
						seat.Space = space
						previous = point
					}
				case vault != noBlockedVault && deniedActor == 0 && input.Tick >= seat.NextProtectionSample:
					deniedActor = player.Actor
					denial = protectionDenial{Map: w.layout.Key, MapRevision: w.state.Revision, Reason: "vault_locked",
						Vault: vault, Before: previous, After: seat.Position, Proposed: point}
				}
			}
		}
		if fighting && (dungeon == nil || w.layout.Dungeon.StreamMap) {
			w.focus(seat.Position, previous, seat.Space)
		}
	}
	if fighting && (dungeon == nil || w.layout.Dungeon.StreamMap) {
		w.updateResidency()
	} else if started {
		w.activateWholeDungeon()
	}
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands)), SignalResults: results}
	frame.Events = bossResetEvents(frame.Events, bossResets)
	if fighting && (w.layout.SpatialCampaign || dungeon != nil) {
		w.advanceSpatialGuardFocus()
	}
	w.advanceSpatialProjectiles(input.Tick, &frame, fighting)
	for i, command := range input.Commands {
		seat := w.state.Seats[command.Actor]
		if seat == nil || seat.fighter().Health <= 0 || seat.Revival.Accident != "" || dungeon.frozen() ||
			seat.Formation != nil && seat.Formation.Growth.Held(input.Tick) ||
			seat.Formation != nil && command.ControlledActor != seat.fighter().Actor {
			continue
		}
		if command.Kind == combat.SwitchFighterAction {
			maySwitch := dungeon != nil || !w.layout.ForbidCharacterSwitch && (seat.Activity == nil || !seat.Activity.LockCharacterSwitch)
			if maySwitch && len(command.Payload) == 1 {
				outgoing := seat.fighter()
				if w.switchFighter(seat, int(command.Payload[0])) {
					w.interruptSpatialCharges(command.Actor, outgoing, true, &frame)
					frame.CommandApplied[i] = true
				}
			}
			continue
		}
		if !fighting {
			continue
		}
		if command.Kind == spatial.InspectVaultAction {
			result := w.inspectVault(seat, command.Payload)
			if result != 0 {
				if len(frame.CommandResponses) == 0 {
					frame.CommandResponses = make([][]byte, len(input.Commands))
				}
				frame.CommandResponses[i] = []byte{result}
				frame.CommandApplied[i] = true
			}
		} else if attack, found := w.attacks[command.Kind]; found {
			grants := seat.profile().ProjectileActions
			if command.Kind != combat.MeleeAction && len(grants) > 0 && !slices.Contains(grants, command.Kind) {
				continue
			}
			if len(command.Payload) == 0 || command.Payload[0] > 3 {
				continue
			}
			aim, tier, release, applied := w.spatialChargeInput(command, seat.fighter(), 1)
			if release {
				applied = w.actionReady(command, seat, i, &frame)
				if applied {
					command.Payload = aim
					w.attack(command, seat, attack, tier, &frame.Events)
				}
			}
			frame.CommandApplied[i] = applied
		} else {
			frame.CommandApplied[i] = w.castSpatialProjectile(command, seat, i, &frame)
		}
	}
	if err := w.advanceDungeon(input, &frame); err != nil {
		return netcode.Frame{}, err
	}
	w.recoverSpatialBeacons(input.Players, &frame)
	w.advanceSpatialRevivalClocks(input)
	if err := w.publishSpatialMechanisms(input, mechanisms, &frame); err != nil {
		return netcode.Frame{}, err
	}
	if dungeon != nil && dungeon.Phase == combat.DungeonReturning && !wasReturning {
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: combat.DungeonReturningEvent})
	}
	// Leave gameplay its entire event budget. The diagnostic is visible only
	// to the host's post-apply observer.
	if deniedActor != 0 && len(frame.Events) < w.config.MaxEventsPerTick {
		data, _ := json.Marshal(denial) // All fields have infallible JSON encodings.
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: SpatialProtectionDeniedEvent, Source: deniedActor,
			ServerData: data, Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{}}})
		w.state.Seats[deniedActor].NextProtectionSample = input.Tick + netcode.Tick(w.config.TicksPerSecond)
	}
	frame.Actors = w.actors()
	frame.PendingWorldWork = w.keepsProjectileWork()
	return frame, nil
}

func (w *spatialExpedition) inspectVault(seat *spatialSeat, payload []byte) byte {
	if len(payload) != 4 {
		return 0
	}
	index := binary.LittleEndian.Uint32(payload)
	if int(index) >= len(w.mapDef.Vaults) {
		return 0
	}
	vault := w.mapDef.Vaults[index]
	state := seat.Vaults[index]
	if state&vaultKey == 0 && seat.Position.Near(vault.Key, 1_600) {
		if seat.Vaults == nil {
			seat.Vaults = make(map[uint32]uint8)
		}
		seat.Vaults[index] = vaultKey
		return 1
	}
	if state == vaultKey && vault.Volume.Contains(seat.Position) && seat.Position.Near(vault.Chest, 1_600) {
		seat.Vaults[index] = vaultKey | vaultClaimed
		return 2
	}
	return 0
}

func (w *spatialExpedition) actionReady(command netcode.Command, seat *spatialSeat, index int, frame *netcode.Frame) bool {
	ready := seat.fighter().Ready[command.Kind]
	if w.state.Tick >= ready {
		return true
	}
	if command.CanDefer(w.state.Tick, ready) {
		deferCombatCommand(&frame.CommandDeferredUntil, len(frame.CommandApplied), index, ready)
	}
	return false
}

func (w *spatialExpedition) attack(command netcode.Command, seat *spatialSeat, attack spatial.Attack, tier int, events *[]netcode.WorldEvent) {
	fighter := seat.fighter()
	base := (combat.FighterAttributes{}).Effective()
	stats := seat.profile().Attributes.Effective()
	damage := int32(min(1_000_000, (int64(attack.Damage)*int64(*stats.Damage)+int64(*base.Damage)/2)/int64(*base.Damage)+
		int64(seat.profile().ActionDamageBonus(command.Kind))))
	wait, damage := chargedTiming(attack.Hold, tier, attack.CooldownMS, damage)
	fighter.setReady(command.Kind, w.state.Tick+w.residencyTicks(wait))
	event := netcode.WorldEvent{Kind: 3, Source: fighter.Actor}
	origin := attack.WorldOrigin(seat.Position, command.Payload[0], w.mapDef.Body)
	var additional []*combat.HitTarget
	if command.Sequence != 0 {
		event.Origin = command.PredictionOrigin(0)
	}
	// Preserve the action event before any resulting defeat notifications.
	actionEvent := len(*events)
	*events = append(*events, netcode.WorldEvent{})
	var effect uint32
	publish := func() {
		if event.Kind == ArenaHitEvent {
			event.Payload = combat.EncodeHit(seat.profile().Element, command.Kind, additional...)
		}
		event.Recipients = &netcode.EventRecipients{Only: []netcode.ActorID{command.Actor}}
		(*events)[actionEvent] = event
	}
	var hit map[uint32]struct{}
	if len(attack.Boxes) > 1 {
		hit = make(map[uint32]struct{})
	}
	scale := func(length int32) int32 {
		return int32(max(-int64(spatial.CoordinateLimit), min(int64(spatial.CoordinateLimit),
			int64(length)*int64(*stats.Range)/int64(*base.Range))))
	}
	for _, shape := range attack.Boxes {
		if damage == 0 || *stats.Range == 0 {
			break
		}
		shape.Min.Z, shape.Max.Z = scale(shape.Min.Z), scale(shape.Max.Z)
		box := attack.WorldBox(shape, seat.Position, command.Payload[0])
		w.scratch = w.targets.query(box, w.scratch)
		slices.Sort(w.scratch)
		for _, target := range w.scratch {
			_, alreadyHit := hit[target]
			if _, active := w.active[target]; !active || w.regionSpaces[w.guardRegion[target]] != seat.Space || alreadyHit || w.health(target) == 0 ||
				!w.lib.cylinderOverlaps(w.guardPosition(target), w.mapDef.Body, box) ||
				!w.strikeReachesCylinder(seat, origin, box, w.guardPosition(target)) {
				continue
			}
			if len(additional) == spatialHitsPerNotice-1 {
				publish()
				effect++
				event = netcode.WorldEvent{Kind: 3, Source: fighter.Actor}
				if command.Sequence != 0 {
					event.Origin = command.PredictionOrigin(effect)
				}
				additional = additional[:0]
				actionEvent = len(*events)
				*events = append(*events, netcode.WorldEvent{})
			}
			dealt := w.hitSpatialGuard(target, command.Actor, fighter.Actor, damage, events)
			// A cast applies once to each guard even if several authored boxes overlap.
			if event.Kind == 3 {
				event.Kind, event.Target, event.Value = ArenaHitEvent, spatialGuardBase+netcode.ActorID(target), dealt
			} else {
				additional = append(additional, &combat.HitTarget{Actor: uint32(spatialGuardBase) + target, Damage: dealt})
			}
			if hit != nil {
				hit[target] = struct{}{}
			}
		}
	}
	publish()
}

func (w *spatialExpedition) hitSpatialGuard(target uint32, seat, fighter netcode.ActorID, damage int32, events *[]netcode.WorldEvent) int32 {
	if damage <= 0 || w.health(target) <= 0 {
		return 0
	}
	w.lockSpatialGuardEncounter(target)
	damage = min(w.health(target), damage)
	w.damageGuard(target, damage)
	if seat != 0 {
		w.addGuardContributor(target, seat)
		w.provokeSpatialGuard(target, seat, fighter)
	}
	if w.health(target) == 0 {
		w.state.Dungeon.recordDefeat(w.layout.Dungeon, target+1, fighter)
		w.recordSpatialGuardDefeat(target, seat, fighter, events)
	}
	return damage
}

func (w *spatialExpedition) lockSpatialGuardEncounter(id uint32) {
	if w.layout.EncounterScaling == nil || w.state.Dungeon != nil || w.state.GuardEncounters[id].Level != 0 {
		return
	}
	rank := w.state.WorldRank.Level
	percent, damagePercent := w.layout.EncounterScaling.CombatPercent(rank, max(1, w.connectedPlayers))
	maximum := int32(min(1_000_000, (int64(w.guards[id].Health)*int64(percent)+50)/100))
	damage := int32(min(1_000_000, (int64(w.guardCombat[id].Damage)*int64(damagePercent)+50)/100))
	if w.state.GuardEncounters == nil {
		w.state.GuardEncounters = make(map[uint32]spatialGuardEncounter)
	}
	w.state.GuardEncounters[id] = spatialGuardEncounter{Level: rank, MaxHealth: maximum, Damage: damage}
	w.state.GuardHealth[id] = maximum
}

func (w *spatialExpedition) addGuardContributor(guard uint32, seat netcode.ActorID) {
	seats := w.state.GuardContributors[guard]
	if slices.Contains(seats, seat) {
		return
	}
	if w.state.GuardContributors == nil {
		w.state.GuardContributors = make(map[uint32][]netcode.ActorID)
	}
	w.state.GuardContributors[guard] = append(seats, seat)
}

func (w *spatialExpedition) removeGuardContributor(seat netcode.ActorID) {
	for _, participants := range []map[uint32][]netcode.ActorID{w.state.GuardContributors, w.state.GuardEngaged} {
		for guard, seats := range participants {
			if index := slices.Index(seats, seat); index >= 0 {
				seats = slices.Delete(seats, index, index+1)
				if len(seats) == 0 {
					delete(participants, guard)
				} else {
					participants[guard] = seats
				}
			}
		}
	}
}

func (w *spatialExpedition) recordSpatialGuardDefeat(id uint32, seat, fighter netcode.ActorID, events *[]netcode.WorldEvent) {
	contributors := w.state.GuardContributors[id]
	delete(w.state.GuardContributors, id)
	slices.Sort(contributors)
	level := w.state.WorldRank.Level
	if encounter := w.state.GuardEncounters[id]; encounter.Level != 0 {
		level = encounter.Level
	}
	position := w.guardPosition(id)
	event := exploration.GuardDefeatAt(netcode.WorldEvent{Kind: ArenaDefeatedEvent, Source: fighter,
		Target: spatialGuardBase + netcode.ActorID(id)}, netcode.SpatialPosition{X: position.X, Y: position.Y, Z: position.Z},
		w.regionSpaces[w.guardRegion[id]], seat, contributors, level)
	exploration.CaptureGuardRosters(&event, func(actor netcode.ActorID) ([]string, bool) {
		if w.state.Dungeon == nil && w.layout.SpatialCampaign && !slices.Contains(w.state.GuardEngaged[id], actor) {
			return nil, true
		}
		joined := w.state.Seats[actor]
		if joined == nil || joined.Formation == nil {
			return nil, false
		}
		var roster []string
		for _, body := range joined.Formation.Bodies {
			if !body.Trial {
				roster = append(roster, body.ID)
			}
		}
		return roster, true
	})
	delete(w.state.GuardFocus, id)
	delete(w.state.GuardEngaged, id)
	if !w.layout.PublishesSpatialGuardDefeats() {
		event.Recipients = &netcode.EventRecipients{Only: []netcode.ActorID{}}
	}
	*events = append(*events, event)
	if seconds, permanent := w.layout.GuardRespawn(id + 1); permanent {
		w.startGuardCooldown(id, ^netcode.Tick(0))
	} else if seconds != 0 {
		w.startGuardCooldown(id, netcode.Tick(seconds)*netcode.Tick(w.config.TicksPerSecond))
	}
}

func (w *spatialExpedition) startGuardCooldown(id uint32, duration netcode.Tick) {
	if w.state.GuardCooldowns == nil {
		w.state.GuardCooldowns = make(map[uint32]netcode.Tick)
	}
	w.state.GuardHealth[id] = 0
	if duration == ^netcode.Tick(0) {
		w.state.GuardCooldowns[id] = duration
	} else {
		w.state.GuardCooldowns[id] = w.state.Tick + duration
	}
}

func (w *spatialExpedition) refreshSpatialGuard(id uint32) bool {
	due := w.state.GuardCooldowns[id]
	if due == 0 || w.state.Tick < due {
		return false
	}
	delete(w.state.GuardCooldowns, id)
	delete(w.state.GuardEncounters, id)
	delete(w.state.GuardReady, id)
	delete(w.state.GuardHealth, id)
	delete(w.state.GuardPositions, id)
	w.bumpGuardMotion(id)
	return true
}

func (w *spatialExpedition) attackOccluded(seat *spatialSeat, origin, target spatial.Point) bool {
	if w.crossesSpatialDoor(origin, target, spatial.Cylinder{Radius: 1, Height: 1}, w.worldObjects.active) {
		return true
	}
	// Restricted volumes are also gameplay barriers when attacked without
	// the key. This scratch is separate from the outer target iteration.
	var scratch [8]uint32
	sweep := spatial.Between(origin, target)
	if slices.ContainsFunc(w.meleeBlockers.query(sweep, scratch[:0]), func(index uint32) bool {
		return w.mapDef.MeleeBlockers[index].Crosses(origin, target)
	}) {
		return true
	}
	return slices.ContainsFunc(w.vaults.query(sweep, scratch[:0]), func(index uint32) bool {
		return seat.Vaults[index]&vaultKey == 0 &&
			w.mapDef.Vaults[index].Volume.Crosses(origin, target)
	})
}

// Only points in the box/cylinder intersection can establish a line of
// contact. Sampling the edges allows a target partially exposed by cover.
func (w *spatialExpedition) strikeReachesCylinder(seat *spatialSeat, origin spatial.Point, box spatial.Box, feet spatial.Point) bool {
	body := w.mapDef.Body
	bodyBounds := body.Bounds(feet)
	minX, maxX := max(box.Min.X, bodyBounds.Min.X), min(box.Max.X, bodyBounds.Max.X)
	minY, maxY := max(box.Min.Y, bodyBounds.Min.Y), min(box.Max.Y, bodyBounds.Max.Y)
	minZ, maxZ := max(box.Min.Z, bodyBounds.Min.Z), min(box.Max.Z, bodyBounds.Max.Z)
	if minX > maxX || minY > maxY || minZ > maxZ {
		return false
	}
	xs := [3]int32{max(minX, min(feet.X, maxX)), minX, maxX}
	zs := [3]int32{max(minZ, min(feet.Z, maxZ)), minZ, maxZ}
	ys := [3]int32{minY + (maxY-minY)/2, minY, maxY}
	radius := int64(body.Radius)
	for _, x := range xs {
		for _, z := range zs {
			dx, dz := int64(x-feet.X), int64(z-feet.Z)
			if dx*dx+dz*dz > radius*radius {
				continue
			}
			for _, y := range ys {
				if !w.attackOccluded(seat, origin, spatial.Point{X: x, Y: y, Z: z}) {
					return true
				}
			}
		}
	}
	return false
}

func (w *spatialExpedition) health(id uint32) int32 {
	if value, changed := w.state.GuardHealth[id]; changed {
		return value
	}
	return w.guards[id].Health
}

func (w *spatialExpedition) damageGuard(id uint32, damage int32) {
	w.state.GuardHealth[id] = max(0, w.health(id)-damage)
	if _, resident := w.warmActors[id]; resident {
		w.warmActors[id] = w.guardState(id)
	}
}

func (w *spatialExpedition) guardState(id uint32) netcode.ActorState {
	guard := w.guards[id]
	actor := spatialActor(spatialGuardBase+netcode.ActorID(id), w.guardPosition(id), w.regionSpaces[w.guardRegion[id]], 0)
	actor.MotionRevision = w.state.GuardMotion[id]
	return combat.WithView(actor, &combat.View{
		Health: w.health(id), MaxHealth: max(guard.Health, w.state.GuardEncounters[id].MaxHealth), HitRadius: uint32(w.mapDef.Body.Radius),
	})
}

func (w *spatialExpedition) actors() []netcode.ActorState {
	result := make([]netcode.ActorState, 0, len(w.state.Seats)+len(w.active))
	for id, seat := range w.state.Seats {
		result = w.appendSeatActors(result, id, seat)
	}
	for id := range w.active {
		result = append(result, w.warmActors[id])
	}
	slices.SortFunc(result, func(a, b netcode.ActorState) int { return cmp.Compare(a.ID, b.ID) })
	return result
}

func spatialActor(id netcode.ActorID, point spatial.Point, space uint32, speed int32) netcode.ActorState {
	return netcode.ActorState{ID: id, X: point.X, Y: point.Y, Z: point.Z, Space: space, MoveUnitsPerTick: speed}
}

func (w *spatialExpedition) SaveReplayState() ([]byte, error) {
	state := w.state
	state.Mechanisms = w.worldObjects.checkpoint()
	state.MechanismCells = slices.SortedFunc(maps.Keys(w.worldObjects.visible), func(a, b netcode.ChunkID) int {
		return cmp.Or(cmp.Compare(a.Space, b.Space), cmp.Compare(a.X, b.X), cmp.Compare(a.Z, b.Z))
	})
	return json.Marshal(state)
}

func (w *spatialExpedition) RestoreReplayState(data []byte) error {
	var state spatialState
	if err := json.Unmarshal(data, &state); err != nil {
		return err
	}
	if state.Revision != w.state.Revision || len(state.Seats) > w.config.MaxPlayers ||
		state.Seats == nil || state.GuardHealth == nil || state.GuardUntil == nil || state.Resident == nil ||
		state.NextFighter < firstFormationActor || state.NextFighter > spatialGuardBase ||
		!state.Dungeon.valid(w.layout.Dungeon, state.Tick) || !state.WorldRank.Valid() || !state.GuardStage.ValidFor(len(w.guards)) ||
		!validBeaconImage(w.layout, state.BeaconUnlocks) {
		return errors.New("spatial checkpoint belongs to a different map or room configuration")
	}
	objects, err := w.restoreSpatialMechanisms(state)
	if err != nil {
		return err
	}
	used := make(map[netcode.ActorID]bool)
	for id, seat := range state.Seats {
		if id == 0 || id >= firstFormationActor || seat == nil ||
			!w.validSpatialActivity(seat.Activity) ||
			(seat.Formation != nil) != w.layout.UsesSpatialFormation() ||
			w.spaceAt(seat.Position) != seat.Space {
			return fmt.Errorf("invalid spatial checkpoint seat %d", id)
		}
		if allowed, _ := w.positionVerdict(seat.Position, seat.Position, seat, objects.active); !allowed {
			return fmt.Errorf("invalid spatial checkpoint seat position %d", id)
		}
		if err := seat.validFormation(state.NextFighter, state.Tick, used); err != nil {
			return err
		}
		if seat.LastBeacon != "" {
			if point, found := w.layout.Revival(seat.LastBeacon); !found || !point.Unlocked(state.BeaconUnlocks) {
				return errors.New("invalid spatial beacon checkpoint")
			}
		}
		for index, value := range seat.Vaults {
			if int(index) >= len(w.mapDef.Vaults) || value != vaultKey && value != (vaultKey|vaultClaimed) {
				return fmt.Errorf("invalid vault state for seat %d", id)
			}
		}
	}
	for id, health := range state.GuardHealth {
		if int(id) >= len(w.guards) || health < 0 || health > max(w.guards[id].Health, state.GuardEncounters[id].MaxHealth) {
			return fmt.Errorf("invalid spatial checkpoint guard %d", id)
		}
	}
	for id, encounter := range state.GuardEncounters {
		if int(id) >= len(w.guards) || !exploration.ValidWorldLevel(encounter.Level) ||
			encounter.MaxHealth < w.guards[id].Health || encounter.MaxHealth > 1_000_000 ||
			encounter.Damage < w.guardCombat[id].Damage || encounter.Damage > 1_000_000 {
			return fmt.Errorf("invalid spatial guard encounter %d", id)
		}
	}
	if err := w.validateSpatialGuardFocus(state); err != nil {
		return err
	}
	for id, contributors := range state.GuardContributors {
		if int(id) >= len(w.guards) || state.GuardHealth[id] <= 0 || len(contributors) == 0 {
			return fmt.Errorf("invalid spatial guard contributions %d", id)
		}
		for i, seat := range contributors {
			if state.Seats[seat] == nil || slices.Contains(contributors[:i], seat) {
				return fmt.Errorf("invalid contributor %d for spatial guard %d", seat, id)
			}
		}
	}
	for id, due := range state.GuardCooldowns {
		health, depleted := state.GuardHealth[id]
		_, permanent := w.layout.GuardRespawn(id + 1)
		if int(id) >= len(w.guards) || due == 0 || !depleted || health != 0 || (due == ^netcode.Tick(0)) != permanent {
			return fmt.Errorf("invalid spatial guard cooldown %d", id)
		}
	}
	for id, resident := range state.Resident {
		if int(id) >= len(w.mapDef.Simulation.Regions) || resident.WarmUntil < state.Tick || resident.ActiveUntil > resident.WarmUntil {
			return fmt.Errorf("invalid spatial checkpoint simulation region %d", id)
		}
	}
	for id, until := range state.GuardUntil {
		if int(id) >= len(w.guards) || until < state.Tick || state.GuardStage != nil && !state.GuardStage.Allows(id+1) {
			return fmt.Errorf("invalid spatial checkpoint active guard %d", id)
		}
		if resident, found := state.Resident[w.guardRegion[id]]; !found || resident.ActiveUntil < until {
			return fmt.Errorf("spatial checkpoint lacks the active guard's region %d", id)
		}
	}
	for id := range state.GuardReady {
		if state.Dungeon == nil && !w.layout.SpatialCampaign || int(id) >= len(w.guards) {
			return fmt.Errorf("invalid spatial checkpoint guard attack %d", id)
		}
	}
	if err := w.validateSpatialProjectiles(state); err != nil {
		return err
	}
	if err := w.validateSpatialChargeState(state); err != nil {
		return err
	}
	if (state.Dungeon != nil || w.layout.SpatialCampaign) && state.GuardReady == nil {
		state.GuardReady = make(map[uint32]netcode.Tick)
	}
	if err := state.GuardActivations.restore(w.layout, state.Tick, w.config.TicksPerSecond); err != nil {
		return err
	}
	w.state = state
	w.state.Mechanisms, w.state.MechanismCells = nil, nil
	w.worldObjects = objects
	clear(w.warmActors)
	for id := range state.Resident {
		w.loadRegion(id)
	}
	w.refreshActive()
	return nil
}
