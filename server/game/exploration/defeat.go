package exploration

import (
	"encoding/binary"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// GuardDefeatEvent exposes the impact position to observers. Only the host
// uses the finishing seat and contributing actors for gameplay outcomes.
func GuardDefeatEvent(event netcode.WorldEvent, point Point, finisher netcode.ActorID, participants []netcode.ActorID) netcode.WorldEvent {
	event.Payload = make([]byte, 8)
	binary.LittleEndian.PutUint32(event.Payload, uint32(point.X))
	binary.LittleEndian.PutUint32(event.Payload[4:], uint32(point.Z))
	event.ServerData = binary.LittleEndian.AppendUint32(make([]byte, 0, 4+4*len(participants)), uint32(finisher))
	for _, id := range participants {
		event.ServerData = binary.LittleEndian.AppendUint32(event.ServerData, uint32(id))
	}
	return event
}

func decodeGuardDefeat(event netcode.WorldEvent) (Point, netcode.ActorID, []netcode.ActorID, bool) {
	data := event.ServerData
	if len(event.Payload) != 8 || len(data) < 4 || len(data) > 4+4*netcode.MaxRoomPlayers || len(data)%4 != 0 {
		return Point{}, 0, nil, false
	}
	point := Point{X: int32(binary.LittleEndian.Uint32(event.Payload)), Z: int32(binary.LittleEndian.Uint32(event.Payload[4:]))}
	finisher := netcode.ActorID(binary.LittleEndian.Uint32(data))
	data = data[4:]
	participants := make([]netcode.ActorID, len(data)/4)
	for i := range participants {
		participants[i] = netcode.ActorID(binary.LittleEndian.Uint32(data[4*i:]))
	}
	return point, finisher, participants, true
}
