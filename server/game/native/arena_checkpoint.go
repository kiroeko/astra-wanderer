//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const maxCombatCheckpoint = 256 * 1024

type arenaCheckpointMetadata struct {
	Format, Rate, Revision uint32
	Origin, Tick           netcode.Tick
	Actors                 [ArenaPlayerCapacity]netcode.ActorID
	Profiles               [ArenaPlayerCapacity][7]int32
}

var _ netcode.ReplayCheckpointWorld = (*arena)(nil)

func (a *arena) SaveReplayState() ([]byte, error) {
	state := arenaCheckpointMetadata{Format: 1, Rate: a.rate, Revision: a.revision,
		Origin: a.origin, Tick: a.tick, Actors: a.players}
	for index, profile := range a.profiles {
		state.Profiles[index] = [7]int32{int32(profile.fields), profile.x, profile.z, profile.maxHealth,
			profile.speed, profile.damage, profile.reach}
	}
	length := a.lib.saveCombat(a.handle, nil)
	if length < 1 || length > maxCombatCheckpoint {
		return nil, errors.New("cannot size combat checkpoint")
	}
	metadataSize := binary.Size(state)
	data, err := binary.Append(make([]byte, 0, metadataSize+int(length)+sha256.Size), binary.LittleEndian, state)
	if err != nil {
		return nil, err
	}
	data = data[:len(data)+int(length)]
	if a.lib.saveCombat(a.handle, data[metadataSize:]) != length {
		return nil, errors.New("cannot capture combat checkpoint")
	}
	digest := sha256.Sum256(data)
	return append(data, digest[:]...), nil
}

func (a *arena) RestoreReplayState(data []byte) error {
	var state arenaCheckpointMetadata
	metadataSize := binary.Size(state)
	payloadEnd := len(data) - sha256.Size
	if payloadEnd <= metadataSize || payloadEnd > metadataSize+maxCombatCheckpoint {
		return errors.New("invalid combat checkpoint size")
	}
	digest := sha256.Sum256(data[:payloadEnd])
	if !slices.Equal(data[payloadEnd:], digest[:]) {
		return errors.New("combat checkpoint integrity check failed")
	}
	if _, err := binary.Decode(data[:metadataSize], binary.LittleEndian, &state); err != nil {
		return err
	}
	if state.Format != 1 || state.Rate != a.rate || state.Origin > state.Tick ||
		state.Actors[0] != 0 && state.Actors[0] == state.Actors[1] {
		return errors.New("invalid combat checkpoint metadata")
	}

	next := arena{lib: a.lib, rate: a.rate, revision: state.Revision, origin: state.Origin, tick: state.Tick,
		players: state.Actors, attributes: arenaAttributeProjection{plan: a.attributes.plan}}
	for index, profile := range state.Profiles {
		if next.players[index] >= ArenaNPC || profile[0] < 0 || profile[0] > 31 ||
			next.players[index] == 0 && profile != [7]int32{} {
			return errors.New("invalid combat checkpoint seat")
		}
		next.profiles[index] = nativePlayerProfile{uint32(profile[0]), profile[1], profile[2], profile[3],
			profile[4], profile[5], profile[6]}
	}
	if err := next.reset(); err != nil {
		return err
	}
	if a.lib.restoreCombat(next.handle, data[metadataSize:payloadEnd]) != 0 {
		next.Close()
		return errors.New("cannot restore native combat checkpoint")
	}
	frame, err := next.readFrame()
	if err != nil {
		next.Close()
		return err
	}
	for index, actor := range next.players {
		if (frame.players[index].maxHealth > 0) != (actor != 0) {
			next.Close()
			return errors.New("combat checkpoint seat does not match native state")
		}
	}
	a.Close()
	*a = next
	return nil
}
