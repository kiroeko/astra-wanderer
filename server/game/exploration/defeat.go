package exploration

import (
	"encoding/binary"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// GuardDefeatEvent exposes the impact position to observers. Only the host
// resolves the contributing actor IDs into personal rewards.
func GuardDefeatEvent(event netcode.WorldEvent, point Point, participants []netcode.ActorID) netcode.WorldEvent {
	event.Payload = make([]byte, 8)
	binary.LittleEndian.PutUint32(event.Payload, uint32(point.X))
	binary.LittleEndian.PutUint32(event.Payload[4:], uint32(point.Z))
	event.ServerData = make([]byte, 4*len(participants))
	for i, id := range participants {
		binary.LittleEndian.PutUint32(event.ServerData[4*i:], uint32(id))
	}
	return event
}

func decodeGuardDefeat(event netcode.WorldEvent) (Point, []netcode.ActorID, bool) {
	data := event.ServerData
	if len(event.Payload) != 8 || len(data) < 4 || len(data) > 4*netcode.MaxRoomPlayers || len(data)%4 != 0 {
		return Point{}, nil, false
	}
	point := Point{X: int32(binary.LittleEndian.Uint32(event.Payload)), Z: int32(binary.LittleEndian.Uint32(event.Payload[4:]))}
	participants := make([]netcode.ActorID, len(data)/4)
	for i := range participants {
		participants[i] = netcode.ActorID(binary.LittleEndian.Uint32(data[4*i:]))
	}
	return point, participants, true
}
