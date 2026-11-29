package projectile

import (
	"encoding/binary"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	Collection  = "projectiles"
	RecordBytes = 48
)

func RecordKey(id uint64) netcode.RoomRecord {
	return netcode.RoomRecord{Collection: Collection, ID: strconv.FormatUint(id, 10)}
}

// Region keeps the trajectory basis independent of its position in the AOI
// index. Moving the same payload between cells only delivers it to newly
// interested observers. Update origin, tick and velocity when motion changes.
func (f Flight) Region(basisTick netcode.Tick, origin, placement Point, sequence uint64, action uint32) netcode.RegionChange {
	record := RecordKey(f.ID)
	payload := binary.LittleEndian.AppendUint64(make([]byte, 0, RecordBytes), uint64(basisTick))
	payload = binary.LittleEndian.AppendUint64(payload, uint64(f.ExpiresAt))
	payload = AppendPoint(payload, origin)
	payload = AppendPoint(payload, f.Velocity)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(f.Owner))
	payload = binary.LittleEndian.AppendUint64(payload, sequence)
	record.Data = binary.LittleEndian.AppendUint32(payload, action)
	return netcode.RegionChange{Record: record, X: placement.X, Z: placement.Z, Space: f.Space}
}

func AppendPoint(payload []byte, point Point) []byte {
	return binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(payload, uint32(point.X)), uint32(point.Z))
}
