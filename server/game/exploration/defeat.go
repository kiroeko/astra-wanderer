package exploration

import (
	"encoding/binary"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// GuardDefeatEvent exposes the impact position to observers. Only the host
// uses the finishing seat, contributing actors and locked world level.
func GuardDefeatEvent(event netcode.WorldEvent, point Point, finisher netcode.ActorID, participants []netcode.ActorID, level uint32) netcode.WorldEvent {
	return GuardDefeatAt(event, netcode.SpatialPosition{X: point.X, Z: point.Z}, 0, finisher, participants, level)
}

func GuardDefeatAt(event netcode.WorldEvent, point netcode.SpatialPosition, space uint32, finisher netcode.ActorID, participants []netcode.ActorID, level uint32) netcode.WorldEvent {
	event.Payload = make([]byte, 8)
	binary.LittleEndian.PutUint32(event.Payload, uint32(point.X))
	binary.LittleEndian.PutUint32(event.Payload[4:], uint32(point.Z))
	event.ServerData = binary.LittleEndian.AppendUint32(make([]byte, 0, 16+4*len(participants)), uint32(finisher))
	event.ServerData = binary.LittleEndian.AppendUint32(event.ServerData, level)
	event.ServerData = binary.LittleEndian.AppendUint32(event.ServerData, uint32(point.Y))
	event.ServerData = binary.LittleEndian.AppendUint32(event.ServerData, space)
	for _, id := range participants {
		event.ServerData = binary.LittleEndian.AppendUint32(event.ServerData, uint32(id))
	}
	return event
}

type guardDefeatInfo struct {
	position     netcode.SpatialPosition
	space        uint32
	finisher     netcode.ActorID
	participants []netcode.ActorID
	worldLevel   uint32
}

func decodeGuardDefeat(event netcode.WorldEvent) (guardDefeatInfo, bool) {
	data := event.ServerData
	if len(event.Payload) != 8 || len(data) < 16 || len(data) > 16+4*netcode.MaxRoomPlayers || len(data)%4 != 0 {
		return guardDefeatInfo{}, false
	}
	point := netcode.SpatialPosition{X: int32(binary.LittleEndian.Uint32(event.Payload)), Z: int32(binary.LittleEndian.Uint32(event.Payload[4:])),
		Y: int32(binary.LittleEndian.Uint32(data[8:]))}
	space := binary.LittleEndian.Uint32(data[12:])
	finisher := netcode.ActorID(binary.LittleEndian.Uint32(data))
	level := binary.LittleEndian.Uint32(data[4:])
	if !ValidWorldLevel(level) {
		return guardDefeatInfo{}, false
	}
	data = data[16:]
	participants := make([]netcode.ActorID, len(data)/4)
	for i := range participants {
		participants[i] = netcode.ActorID(binary.LittleEndian.Uint32(data[4*i:]))
	}
	return guardDefeatInfo{position: point, space: space, finisher: finisher, participants: participants, worldLevel: level}, true
}
