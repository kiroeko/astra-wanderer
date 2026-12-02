package spatial

import "encoding/binary"

const (
	ProjectileCollection  = "spatial.projectiles"
	ProjectileRecordBytes = 60
	ProjectileImpactEvent = 43
)

func AppendPoint(payload []byte, point Point) []byte {
	payload = binary.LittleEndian.AppendUint32(payload, uint32(point.X))
	payload = binary.LittleEndian.AppendUint32(payload, uint32(point.Y))
	return binary.LittleEndian.AppendUint32(payload, uint32(point.Z))
}
