package exploration

import (
	"encoding/binary"

	"github.com/kiroeko/astra-wanderer/server/netcode"
)

// DefeatPayload attaches the authoritative drop position and contributing
// actor IDs to an expedition defeat event. The room translates IDs to owners.
func DefeatPayload(point Point, participants []netcode.ActorID) []byte {
	data := make([]byte, 0, 8+4*len(participants))
	data = binary.LittleEndian.AppendUint32(data, uint32(point.X))
	data = binary.LittleEndian.AppendUint32(data, uint32(point.Z))
	for _, id := range participants {
		data = binary.LittleEndian.AppendUint32(data, uint32(id))
	}
	return data
}

func DecodeDefeat(data []byte) (Point, []netcode.ActorID, bool) {
	if len(data) < 12 || len(data) > 40 || len(data)%4 != 0 {
		return Point{}, nil, false
	}
	point := Point{X: int32(binary.LittleEndian.Uint32(data)), Z: int32(binary.LittleEndian.Uint32(data[4:]))}
	participants := make([]netcode.ActorID, 0, (len(data)-8)/4)
	for data = data[8:]; len(data) != 0; data = data[4:] {
		participants = append(participants, netcode.ActorID(binary.LittleEndian.Uint32(data)))
	}
	return point, participants, true
}
