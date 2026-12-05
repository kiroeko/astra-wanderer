//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	maxExpeditionNativeImage   = 1 << 20
	nativeCheckpointOverBudget = -2
)

type expeditionCheckpoint struct {
	Format             uint32
	Map                string
	Rate               uint32
	Tick               netcode.Tick
	Seats              []expeditionCheckpointSeat
	Completed          []uint32           `json:",omitempty"`
	Loaded             bool               `json:",omitempty"`
	GuardStage         *combat.GuardStage `json:",omitempty"`
	GuardStageRevision uint64             `json:",omitempty"`
	WorldRank          exploration.WorldRank
	Hits               []expeditionCheckpointHits  `json:",omitempty"`
	GuardEngaged       []expeditionCheckpointHits  `json:",omitempty"`
	Guards             []expeditionCheckpointGuard `json:",omitempty"`
	GuardActivations   guardActivations            `json:",omitzero"`
	Residency          *expeditionResidencyImage   `json:",omitempty"`
	Mechanisms         *expeditionMechanismImage   `json:",omitempty"`
	Projectiles        expeditionProjectileImage
	BeaconUnlocks      map[string]time.Time `json:",omitempty"`
}

type expeditionCheckpointSeat struct {
	Actor                 netcode.ActorID
	Profile               [7]int32
	Revision              uint32
	ProjectileGrants      []uint32              `json:",omitempty"`
	RangedDamageBonus     int32                 `json:",omitempty"`
	ProjectileDamageBonus map[uint32]int32      `json:",omitempty"`
	Element               combat.AttackElement  `json:",omitempty"`
	Activity              combat.ActivityPolicy `json:",omitzero"`
	Campaign              bool                  `json:",omitempty"`
	MeleeSequence         uint64                `json:",omitempty"`
}

type expeditionCheckpointHits struct {
	Guard   netcode.ActorID
	Players []netcode.ActorID
}

type expeditionCheckpointGuard struct {
	Actor netcode.ActorID
	guardInstance
}

var _ netcode.ReplayCheckpointWorld = (*expedition)(nil)

func (e *expedition) SaveReplayState() ([]byte, error) {
	saved := expeditionCheckpoint{Format: 1, Map: e.layout.Key, Rate: e.rate, Tick: e.tick,
		Seats: make([]expeditionCheckpointSeat, len(e.players)), Loaded: e.worldEncounterStateLoaded,
		GuardStage: e.guardStage, GuardStageRevision: e.guardStageRevision,
		WorldRank: e.worldRank, GuardActivations: e.guardActivations,
		Residency: e.residency.checkpoint(), Mechanisms: e.worldObjects.checkpoint(), Projectiles: e.projectiles.checkpoint(),
		BeaconUnlocks: e.beaconUnlocks}
	for index, id := range e.players {
		profile := e.profiles[index]
		saved.Seats[index] = expeditionCheckpointSeat{
			Actor: id, Profile: [7]int32{int32(profile.fields), profile.x, profile.z, profile.maxHealth, profile.speed, profile.damage, profile.reach},
			Revision: e.revisions[index], ProjectileGrants: e.projectileGrants[index], RangedDamageBonus: e.rangedDamageBonus[index], Activity: e.activities[index],
			ProjectileDamageBonus: e.projectileDamageBonuses[index],
			Element:               e.elements[index],
			Campaign:              e.campaign[index], MeleeSequence: e.meleeSequences[index]}
	}
	saved.Completed = slices.Sorted(maps.Keys(e.completedGuards))
	saved.Hits = checkpointParticipants(e.hits)
	saved.GuardEngaged = checkpointParticipants(e.guardEngaged)
	for _, guard := range slices.Sorted(maps.Keys(e.guardInstances)) {
		saved.Guards = append(saved.Guards, expeditionCheckpointGuard{guard, e.guardInstances[guard]})
	}
	metadata, err := json.Marshal(saved)
	if err != nil {
		return nil, err
	}
	length := e.lib.saveCombat(e.handle, nil)
	if length == nativeCheckpointOverBudget || length > maxExpeditionNativeImage {
		return nil, fmt.Errorf("expedition native image: %w", netcode.ErrRoomCheckpointBudget)
	}
	if length < 1 {
		return nil, errors.New("cannot size expedition native checkpoint")
	}
	// Store the native image outside JSON. The room already encodes this byte
	// buffer, so an inner encoding would reduce the space available to history.
	size := 4 + len(metadata) + int(length) + sha256.Size
	if size > netcode.MaxRoomCheckpointBytes {
		return nil, fmt.Errorf("expedition world image: %w", netcode.ErrRoomCheckpointBudget)
	}
	data := binary.LittleEndian.AppendUint32(make([]byte, 0, size), uint32(len(metadata)))
	data = append(data, metadata...)
	nativeStart := len(data)
	data = data[:nativeStart+int(length)]
	written := e.lib.saveCombat(e.handle, data[nativeStart:])
	if written == nativeCheckpointOverBudget {
		return nil, fmt.Errorf("expedition native image: %w", netcode.ErrRoomCheckpointBudget)
	}
	if written != length {
		return nil, errors.New("cannot capture expedition native checkpoint")
	}
	digest := sha256.Sum256(data)
	return append(data, digest[:]...), nil
}

func decodeExpeditionCheckpoint(data []byte) (expeditionCheckpoint, []byte, error) {
	var saved expeditionCheckpoint
	if len(data) <= 4+sha256.Size || len(data) > netcode.MaxRoomCheckpointBytes {
		return saved, nil, errors.New("invalid expedition checkpoint size")
	}
	payloadEnd := len(data) - sha256.Size
	metadataEnd := 4 + int(binary.LittleEndian.Uint32(data))
	if metadataEnd <= 4 || metadataEnd >= payloadEnd || payloadEnd-metadataEnd > maxExpeditionNativeImage {
		return saved, nil, errors.New("invalid expedition checkpoint framing")
	}
	digest := sha256.Sum256(data[:payloadEnd])
	if !bytes.Equal(digest[:], data[payloadEnd:]) {
		return saved, nil, errors.New("expedition checkpoint integrity check failed")
	}
	decoder := json.NewDecoder(bytes.NewReader(data[4:metadataEnd]))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&saved); err != nil {
		return saved, nil, fmt.Errorf("decode expedition checkpoint: %w", err)
	}
	if decoder.Decode(new(any)) != io.EOF || saved.Format != 1 || saved.Tick >= 1<<52 {
		return saved, nil, errors.New("invalid expedition checkpoint metadata")
	}
	return saved, data[metadataEnd:payloadEnd], nil
}

func (e *expedition) RestoreReplayState(data []byte) error {
	saved, native, err := decodeExpeditionCheckpoint(data)
	if err != nil {
		return err
	}
	if saved.Map != e.layout.Key || saved.Rate != e.rate || len(saved.Seats) != len(e.players) ||
		!saved.WorldRank.Valid() || !e.layout.UsesWorldRank() && saved.WorldRank.Level != 1 {
		return errors.New("expedition checkpoint belongs to a different map or runtime")
	}
	next := expedition{lib: e.lib, layout: e.layout, catalog: e.catalog, rewardSeats: e.rewardSeats,
		projectilePrincipals: e.projectilePrincipals, defeatRoster: e.defeatRoster, modifiers: e.modifiers}
	if err := next.configureRuntime(len(e.players), len(e.npcs), len(e.events), e.rate); err != nil {
		return err
	}
	defer next.Close()
	next.tick, next.worldEncounterStateLoaded = saved.Tick, saved.Loaded
	if !next.validGuardStage(saved.GuardStage) {
		return errors.New("invalid guard stage in expedition checkpoint")
	}
	next.guardStage, next.guardStageRevision = saved.GuardStage, saved.GuardStageRevision
	next.worldRank = saved.WorldRank
	if !validBeaconImage(e.layout, saved.BeaconUnlocks) {
		return errors.New("invalid expedition beacon checkpoint")
	}
	if err := next.configureSafeZones(saved.BeaconUnlocks); err != nil {
		return err
	}
	if err := next.restoreExpeditionActors(saved); err != nil {
		return err
	}
	if err := next.restoreMechanisms(saved.Mechanisms); err != nil {
		return err
	}
	if err := next.restoreResidency(saved.Residency); err != nil {
		return err
	}
	if saved.Mechanisms != nil && next.residency.visible == nil {
		return errors.New("expedition mechanism checkpoint has no regional world")
	}
	next.worldObjects.visible = next.residency.visible
	if err := next.restoreProjectiles(saved.Projectiles); err != nil {
		return err
	}
	if next.lib.restoreCombat(next.handle, native) != 0 {
		return errors.New("cannot restore expedition native checkpoint")
	}
	if next.lib.readExpedition(next.handle, &next.last, next.fighters, next.applied, next.npcs, next.events) != 0 {
		return errors.New("cannot read the restored expedition native state")
	}
	for index, actor := range next.players {
		if (next.fighters[index].maxHealth > 0) != (actor != 0) {
			return errors.New("restored native state does not match expedition seats")
		}
		if next.meleeSequences[index] != 0 && next.fighters[index].impactTick <= saved.Tick {
			return errors.New("restored expedition attack has no pending impact")
		}
	}
	for _, npc := range next.npcs[:next.last.npcCount] {
		guard := next.actorID(npc.code)
		instance := next.guardInstances[guard]
		if !next.checkpointGuard(guard) || !next.allowsGuard(uint32(guard-ArenaNPC)+1) || instance.Defeat != 0 && npc.fighter.health > 0 ||
			instance.Defeat == 0 && instance.RespawnAt != 0 {
			return errors.New("unknown native guard in expedition checkpoint")
		}
	}
	next.residency.status.ActiveGuards = int(next.last.npcCount)
	e.Close()
	*e = next
	next.handle = 0
	return nil
}

func checkpointParticipants(participants map[netcode.ActorID]map[netcode.ActorID]struct{}) []expeditionCheckpointHits {
	var saved []expeditionCheckpointHits
	for _, guard := range slices.Sorted(maps.Keys(participants)) {
		saved = append(saved, expeditionCheckpointHits{guard, slices.Sorted(maps.Keys(participants[guard]))})
	}
	return saved
}

func restoreParticipants(dst map[netcode.ActorID]map[netcode.ActorID]struct{}, items []expeditionCheckpointHits,
	players map[netcode.ActorID]bool, validGuard func(netcode.ActorID) bool) error {
	for _, item := range items {
		if !validGuard(item.Guard) || dst[item.Guard] != nil {
			return errors.New("invalid guard participation in expedition checkpoint")
		}
		participants := make(map[netcode.ActorID]struct{}, len(item.Players))
		for _, actor := range item.Players {
			if _, duplicate := participants[actor]; duplicate || !players[actor] {
				return errors.New("invalid participant in expedition checkpoint")
			}
			participants[actor] = struct{}{}
		}
		dst[item.Guard] = participants
	}
	return nil
}

func (e *expedition) restoreExpeditionActors(saved expeditionCheckpoint) error {
	players := make(map[netcode.ActorID]bool, len(saved.Seats))
	for index, seat := range saved.Seats {
		p := seat.Profile
		if seat.Actor >= ArenaNPC || seat.Actor != 0 && players[seat.Actor] || p[0] < 0 || p[0] > 31 ||
			seat.Actor == 0 && (p != [7]int32{} || len(seat.ProjectileGrants) != 0 || seat.RangedDamageBonus != 0 || seat.Element != 0 ||
				len(seat.ProjectileDamageBonus) != 0 || seat.Activity != (combat.ActivityPolicy{}) || seat.Campaign || seat.MeleeSequence != 0) {
			return errors.New("invalid seat in expedition checkpoint")
		}
		profile := combat.PlayerProfile{RangedDamageBonus: seat.RangedDamageBonus, ProjectileActions: seat.ProjectileGrants,
			ProjectileDamageBonus: seat.ProjectileDamageBonus, Activity: &seat.Activity, Element: seat.Element}
		values := []**int32{&profile.Attributes.MaxHealth, &profile.Attributes.MoveSpeed, &profile.Attributes.Damage, &profile.Attributes.Range}
		for offset, value := range values {
			if p[0]&(1<<(offset+1)) != 0 {
				*value = &p[offset+3]
			}
		}
		if err := profile.Validate(); err != nil {
			return fmt.Errorf("invalid expedition checkpoint seat attributes: %w", err)
		}
		if err := e.layout.ValidateProjectileAdmission(profile.ProjectileActions); err != nil {
			return err
		}
		if !e.validGuardStage(seat.Activity.GuardStage) {
			return errors.New("invalid seat guard stage in expedition checkpoint")
		}
		players[seat.Actor] = seat.Actor != 0
		e.players[index], e.revisions[index] = seat.Actor, seat.Revision
		e.profiles[index] = nativePlayerProfile{uint32(p[0]), p[1], p[2], p[3], p[4], p[5], p[6]}
		e.activities[index] = seat.Activity
		e.campaign[index] = seat.Campaign
		e.meleeSequences[index] = seat.MeleeSequence
		e.projectileGrants[index] = seat.ProjectileGrants
		e.rangedDamageBonus[index] = seat.RangedDamageBonus
		e.projectileDamageBonuses[index] = seat.ProjectileDamageBonus
		e.elements[index] = seat.Element
	}
	if saved.Loaded {
		e.completedGuards = make(map[uint32]bool, len(saved.Completed))
	}
	for _, guard := range saved.Completed {
		if !saved.Loaded || e.guardKind(guard) != criticalGuard || e.completedGuards[guard] {
			return errors.New("invalid completed guard in expedition checkpoint")
		}
		e.completedGuards[guard] = true
	}
	for _, seat := range e.rewardSeats {
		players[seat] = true
	}
	if err := restoreParticipants(e.hits, saved.Hits, players, e.checkpointGuard); err != nil {
		return err
	}
	if err := restoreParticipants(e.guardEngaged, saved.GuardEngaged, players, e.checkpointGuard); err != nil {
		return err
	}
	e.guardActivations = saved.GuardActivations
	if err := e.guardActivations.restore(e.layout, saved.Tick, e.rate); err != nil {
		return err
	}
	for _, guard := range saved.Guards {
		if _, duplicate := e.guardInstances[guard.Actor]; duplicate || !e.checkpointGuard(guard.Actor) ||
			guard.Defeat > saved.Tick || netcode.Tick(guard.Revision) > saved.Tick || guard.guardInstance == (guardInstance{}) {
			return errors.New("invalid guard incarnation in expedition checkpoint")
		}
		if e.isCriticalGuard(guard.Actor) {
			if guard.RespawnAt != 0 {
				return errors.New("unexpected critical guard respawn in expedition checkpoint")
			}
		} else {
			if e.guardRespawns == nil {
				return errors.New("unexpected ordinary guard incarnation in expedition checkpoint")
			}
			duration := e.guardRespawnDuration(guard.Actor)
			due := guard.RespawnAt
			switch {
			case due == ^netcode.Tick(0):
				if duration != due {
					return errors.New("invalid permanent guard defeat in expedition checkpoint")
				}
			case due != 0 && (due <= saved.Tick || due-saved.Tick > duration ||
				guard.Defeat != 0 && due != guard.Defeat+duration):
				return errors.New("invalid guard respawn in expedition checkpoint")
			case due == 0 && guard.Defeat != 0:
				return errors.New("missing guard respawn in expedition checkpoint")
			case due != 0:
				e.guardRespawns[due] = append(e.guardRespawns[due], guard.Actor)
			}
		}
		e.guardInstances[guard.Actor] = guard.guardInstance
	}
	return nil
}

func (e *expedition) checkpointGuard(id netcode.ActorID) bool {
	return id >= ArenaNPC && uint32(id-ArenaNPC) < uint32(len(e.layout.Guards))
}
