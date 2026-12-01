package exploration

import (
	"encoding/binary"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// GuardDefeatEvent exposes the impact position to observers. Only the host
// uses the finishing seat, contributing actors and locked world level.
func GuardDefeatEvent(event netcode.WorldEvent, point Point, finisher netcode.ActorID, participants []netcode.ActorID, level uint32) netcode.WorldEvent {
	event.Payload = make([]byte, 8)
	binary.LittleEndian.PutUint32(event.Payload, uint32(point.X))
	binary.LittleEndian.PutUint32(event.Payload[4:], uint32(point.Z))
	event.ServerData = binary.LittleEndian.AppendUint32(make([]byte, 0, 8+4*len(participants)), uint32(finisher))
	event.ServerData = binary.LittleEndian.AppendUint32(event.ServerData, level)
	for _, id := range participants {
		event.ServerData = binary.LittleEndian.AppendUint32(event.ServerData, uint32(id))
	}
	return event
}

type guardDefeatInfo struct {
	position     Point
	finisher     netcode.ActorID
	participants []netcode.ActorID
	worldLevel   uint32
}

func decodeGuardDefeat(event netcode.WorldEvent) (guardDefeatInfo, bool) {
	data := event.ServerData
	if len(event.Payload) != 8 || len(data) < 8 || len(data) > 8+4*netcode.MaxRoomPlayers || len(data)%4 != 0 {
		return guardDefeatInfo{}, false
	}
	point := Point{X: int32(binary.LittleEndian.Uint32(event.Payload)), Z: int32(binary.LittleEndian.Uint32(event.Payload[4:]))}
	finisher := netcode.ActorID(binary.LittleEndian.Uint32(data))
	level := binary.LittleEndian.Uint32(data[4:])
	if !ValidWorldLevel(level) {
		return guardDefeatInfo{}, false
	}
	data = data[8:]
	participants := make([]netcode.ActorID, len(data)/4)
	for i := range participants {
		participants[i] = netcode.ActorID(binary.LittleEndian.Uint32(data[4*i:]))
	}
	return guardDefeatInfo{position: point, finisher: finisher, participants: participants, worldLevel: level}, true
}
