//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	SpatialExpeditionRuleset                     = "spatial-expedition/v1"
	spatialGuardBase             netcode.ActorID = 1 << 31
	vaultKey                     uint8           = 1
	vaultClaimed                 uint8           = 2
	noBlockedVault                               = -1
	SpatialProtectionDeniedEvent uint32          = 5
)

type spatialSeat struct {
	Position             spatial.Point
	Space                uint32 `json:",omitempty"`
	Health               int32
	Speed                int32
	Ready                netcode.Tick
	Vaults               map[uint32]uint8
	NextProtectionSample netcode.Tick `json:",omitempty"`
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
	Revision string
	Tick     netcode.Tick
	Seats    map[netcode.ActorID]*spatialSeat
	// Unchanged guards use the authored health. Defeated guards stay defeated
	// after their chunk dormancy and after a room checkpoint is restored.
	GuardHealth map[uint32]int32
	GuardUntil  map[uint32]netcode.Tick
	Resident    map[uint32]spatialResident
}

type spatialExpedition struct {
	lib    *Library
	layout *exploration.Layout
	mapDef *spatial.Definition
	config netcode.RoomConfig
	state  spatialState

	regions, vaults, targets, areas, prewarm octree
	guards                                   []spatial.Guard
	guardRegion                              []uint32
	regionGuards                             [][]uint32
	regionSpaces                             []uint32
	links                                    []spatialPrewarm
	attacks                                  map[uint32]spatial.Attack
	active                                   map[uint32]struct{}
	warmActors                               map[uint32]netcode.ActorState
	wanted                                   map[uint32]bool
	wantedGuards                             map[uint32]struct{}
	scratch                                  []uint32
}

func SpatialExpeditionActions(def *spatial.Definition) []netcode.ActionRegistration {
	actions := make([]netcode.ActionRegistration, 0, len(def.Attacks)+1)
	for _, attack := range def.Attacks {
		actions = append(actions, netcode.ActionRegistration{Kind: attack.Kind, Name: attack.Name, PayloadBytes: []int{1}})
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
	if err := def.Validate(); err != nil {
		return nil, err
	}
	simulation := &def.Simulation
	w := &spatialExpedition{lib: lib, layout: layout, mapDef: def,
		attacks: make(map[uint32]spatial.Attack, len(def.Attacks)), config: netcode.DefaultRoomConfig(),
		active: make(map[uint32]struct{}), wanted: make(map[uint32]bool),
		wantedGuards: make(map[uint32]struct{}), warmActors: make(map[uint32]netcode.ActorState),
		regionGuards: make([][]uint32, len(simulation.Regions)), regionSpaces: make([]uint32, len(simulation.Regions))}
	w.config.MaxPlayers = layout.Capacity
	w.config.MaxActors = max(w.config.MaxActors, layout.Capacity+layout.MinimumGuardSlots())
	w.state = spatialState{Revision: def.Revision(), Seats: make(map[netcode.ActorID]*spatialSeat),
		GuardHealth: make(map[uint32]int32), GuardUntil: make(map[uint32]netcode.Tick), Resident: make(map[uint32]spatialResident)}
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
			w.guards = append(w.guards, guard)
			w.guardRegion = append(w.guardRegion, uint32(i))
			w.regionGuards[i] = append(w.regionGuards[i], id)
			targets = append(targets, octreeEntry{def.Body.Bounds(guard.Position), id})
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
	for _, index := range []struct {
		tree    *octree
		entries []octreeEntry
	}{{&w.regions, regions}, {&w.vaults, vaults}, {&w.targets, targets}, {&w.areas, areas}, {&w.prewarm, triggers}} {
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
	if config.MaxActors-config.MaxPlayers < w.layout.MinimumGuardSlots() || config.MaxEventsPerTick < config.MaxPlayers {
		return errors.New("spatial room needs an actor slot for guards and an event slot per seat")
	}
	w.config = config
	return nil
}

func (w *spatialExpedition) TickRate() uint32 { return w.config.TicksPerSecond }

func (w *spatialExpedition) RecordGrid() netcode.RecordGrid { return w.layout.InterestGrid() }

func (w *spatialExpedition) Close() error {
	w.targets.close()
	w.areas.close()
	w.prewarm.close()
	w.vaults.close()
	w.regions.close()
	return nil
}

func (w *spatialExpedition) InitialFrame() (netcode.Frame, error) {
	return netcode.Frame{Actors: w.actors()}, nil
}

func (w *spatialExpedition) join(change netcode.SeatChange) error {
	if _, exists := w.state.Seats[change.Actor]; change.Actor == 0 || change.Actor >= spatialGuardBase || exists ||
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
	stats := profile.Attributes.Effective()
	seat := &spatialSeat{Position: w.mapDef.Camp, Health: *stats.MaxHealth, Speed: *stats.MoveSpeed}
	if profile.Spawn != nil {
		point := spatial.Point{X: profile.Spawn.X, Y: profile.SpawnY, Z: profile.Spawn.Z}
		// A fresh session has no keys. Validate an old location against the
		// current map and permissions before placing the character there.
		if w.allowsPosition(point, point, seat) {
			seat.Position = point
		}
	}
	seat.Space = w.spaceAt(seat.Position)
	w.state.Seats[change.Actor] = seat
	return nil
}

func (w *spatialExpedition) allowsPosition(from, to spatial.Point, seat *spatialSeat) bool {
	allowed, _ := w.positionVerdict(from, to, seat)
	return allowed
}

func (w *spatialExpedition) positionVerdict(from, to spatial.Point, seat *spatialSeat) (allowed bool, blockedVault int) {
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
	return true, noBlockedVault
}

func (w *spatialExpedition) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	w.state.Tick = input.Tick
	for _, change := range input.Seats {
		if change.Join {
			if err := w.join(change); err != nil {
				return netcode.Frame{}, err
			}
		} else {
			delete(w.state.Seats, change.Actor)
		}
	}
	clear(w.wanted)
	clear(w.wantedGuards)
	var denial protectionDenial
	var deniedActor netcode.ActorID
	for _, player := range input.Players {
		seat := w.state.Seats[player.Actor]
		if seat == nil || !player.Observing {
			continue
		}
		previous := seat.Position
		if player.Position != nil {
			point := spatial.Point{X: player.Position.X, Y: player.Position.Y, Z: player.Position.Z}
			if point != previous {
				allowed, vault := w.positionVerdict(previous, point, seat)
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
		w.focus(seat.Position, previous, seat.Space)
	}
	w.updateResidency()
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands))}
	for i, command := range input.Commands {
		seat := w.state.Seats[command.Actor]
		if seat == nil || seat.Health <= 0 {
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
		} else if event, applied := w.attack(command, seat); applied {
			frame.CommandApplied[i] = true
			frame.Events = append(frame.Events, event)
		}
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
	if state&vaultKey == 0 && nearPoint(seat.Position, vault.Key, 1_600) {
		if seat.Vaults == nil {
			seat.Vaults = make(map[uint32]uint8)
		}
		seat.Vaults[index] = vaultKey
		return 1
	}
	if state == vaultKey && vault.Volume.Contains(seat.Position) && nearPoint(seat.Position, vault.Chest, 1_600) {
		seat.Vaults[index] = vaultKey | vaultClaimed
		return 2
	}
	return 0
}

func nearPoint(a, b spatial.Point, radius int32) bool {
	delta := a.Sub(b)
	squared := func(value int32) int64 { return int64(value) * int64(value) }
	return squared(delta.X)+squared(delta.Y)+squared(delta.Z) <= squared(radius)
}

func (w *spatialExpedition) attack(command netcode.Command, seat *spatialSeat) (netcode.WorldEvent, bool) {
	attack, found := w.attacks[command.Kind]
	if !found || w.state.Tick < seat.Ready || len(command.Payload) != 1 || command.Payload[0] > 3 {
		return netcode.WorldEvent{}, false
	}
	seat.Ready = w.state.Tick + netcode.Tick((uint64(attack.CooldownMS)*uint64(w.config.TicksPerSecond)+999)/1000)
	event := netcode.WorldEvent{Kind: 3, Source: command.Actor}
	var hit map[uint32]struct{}
	if len(attack.Boxes) > 1 {
		hit = make(map[uint32]struct{})
	}
	for _, shape := range attack.Boxes {
		box := attack.WorldBox(shape, seat.Position, command.Payload[0])
		w.scratch = w.targets.query(box, w.scratch)
		slices.Sort(w.scratch)
		for _, target := range w.scratch {
			_, alreadyHit := hit[target]
			if _, active := w.active[target]; !active || w.regionSpaces[w.guardRegion[target]] != seat.Space || alreadyHit || w.health(target) == 0 ||
				!w.lib.cylinderOverlaps(w.guards[target].Position, w.mapDef.Body, box) ||
				w.attackOccluded(seat, w.guards[target].Position) {
				continue
			}
			// A cast applies once to each guard even if several authored boxes overlap.
			if event.Kind == 3 {
				event.Kind, event.Target, event.Value = 2, spatialGuardBase+netcode.ActorID(target), min(w.health(target), attack.Damage)
			}
			if hit != nil {
				hit[target] = struct{}{}
			}
			w.damageGuard(target, attack.Damage)
		}
	}
	event.Recipients = &netcode.EventRecipients{Only: []netcode.ActorID{command.Actor}}
	return event, true
}

func (w *spatialExpedition) attackOccluded(seat *spatialSeat, target spatial.Point) bool {
	// Restricted volumes are also gameplay barriers when attacked without
	// the key. This scratch is separate from the outer target iteration.
	var scratch [8]uint32
	return slices.ContainsFunc(w.vaults.query(spatial.Between(seat.Position, target), scratch[:0]), func(index uint32) bool {
		return seat.Vaults[index]&vaultKey == 0 &&
			w.lib.cylinderCrosses(seat.Position, target, spatial.Cylinder{Radius: 1, Height: 1}, w.mapDef.Vaults[index].Volume)
	})
}

func (w *spatialExpedition) health(id uint32) int32 {
	if value, changed := w.state.GuardHealth[id]; changed {
		return value
	}
	return w.guards[id].Health
}

func (w *spatialExpedition) damageGuard(id uint32, damage int32) {
	w.state.GuardHealth[id] = max(0, w.health(id)-damage)
	w.warmActors[id] = w.guardState(id)
}

func (w *spatialExpedition) guardState(id uint32) netcode.ActorState {
	guard := w.guards[id]
	return combat.WithView(spatialActor(spatialGuardBase+netcode.ActorID(id), guard.Position, w.regionSpaces[w.guardRegion[id]], 0), &combat.View{
		Health: w.health(id), MaxHealth: guard.Health, HitRadius: uint32(w.mapDef.Body.Radius),
	})
}

func (w *spatialExpedition) actors() []netcode.ActorState {
	result := make([]netcode.ActorState, 0, len(w.state.Seats)+len(w.active))
	for id, seat := range w.state.Seats {
		result = append(result, combat.WithView(spatialActor(id, seat.Position, seat.Space, seat.Speed), &combat.View{
			Health: seat.Health, MaxHealth: seat.Health, AttackReadyTick: uint64(seat.Ready),
		}))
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

func (w *spatialExpedition) SaveReplayState() ([]byte, error) { return json.Marshal(w.state) }

func (w *spatialExpedition) RestoreReplayState(data []byte) error {
	var state spatialState
	if err := json.Unmarshal(data, &state); err != nil {
		return err
	}
	if state.Revision != w.state.Revision || len(state.Seats) > w.config.MaxPlayers ||
		state.Seats == nil || state.GuardHealth == nil || state.GuardUntil == nil || state.Resident == nil {
		return errors.New("spatial checkpoint belongs to a different map or room configuration")
	}
	for id, seat := range state.Seats {
		if id == 0 || id >= spatialGuardBase || seat == nil || seat.Health < 1 || seat.Speed < 0 ||
			w.spaceAt(seat.Position) != seat.Space || !w.allowsPosition(seat.Position, seat.Position, seat) {
			return fmt.Errorf("invalid spatial checkpoint seat %d", id)
		}
		for index, value := range seat.Vaults {
			if int(index) >= len(w.mapDef.Vaults) || value != vaultKey && value != (vaultKey|vaultClaimed) {
				return fmt.Errorf("invalid vault state for seat %d", id)
			}
		}
	}
	for id, health := range state.GuardHealth {
		if int(id) >= len(w.guards) || health < 0 || health > w.guards[id].Health {
			return fmt.Errorf("invalid spatial checkpoint guard %d", id)
		}
	}
	for id, resident := range state.Resident {
		if int(id) >= len(w.mapDef.Simulation.Regions) || resident.WarmUntil < state.Tick || resident.ActiveUntil > resident.WarmUntil {
			return fmt.Errorf("invalid spatial checkpoint simulation region %d", id)
		}
	}
	for id, until := range state.GuardUntil {
		if int(id) >= len(w.guards) || until < state.Tick {
			return fmt.Errorf("invalid spatial checkpoint active guard %d", id)
		}
		if resident, found := state.Resident[w.guardRegion[id]]; !found || resident.ActiveUntil < until {
			return fmt.Errorf("spatial checkpoint lacks the active guard's region %d", id)
		}
	}
	w.state = state
	clear(w.warmActors)
	for id := range state.Resident {
		w.loadRegion(id)
	}
	w.refreshActive()
	return nil
}
