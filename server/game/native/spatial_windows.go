//go:build amd64

package native

import (
	"unsafe"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
)

func (lib *Library) makeOctree(root *spatial.Box, entries []octreeEntry) uintptr {
	handle, _, _ := lib.octreeCreate.Call(uintptr(unsafe.Pointer(root)), uintptr(unsafe.Pointer(unsafe.SliceData(entries))), uintptr(len(entries)))
	return handle
}

func (lib *Library) freeOctree(handle uintptr) { lib.octreeDestroy.Call(handle) }

func (lib *Library) queryOctree(handle uintptr, bounds *spatial.Box, ids []uint32) int {
	count, _, _ := lib.octreeQuery.Call(handle, uintptr(unsafe.Pointer(bounds)), uintptr(unsafe.Pointer(unsafe.SliceData(ids))), uintptr(len(ids)))
	return int(count)
}

func (lib *Library) cylinderOverlaps(feet spatial.Point, body spatial.Cylinder, box spatial.Box) bool {
	hit, _, _ := lib.cylinderHit.Call(uintptr(unsafe.Pointer(&feet)), uintptr(body.Radius), uintptr(body.Height), uintptr(unsafe.Pointer(&box)))
	return hit != 0
}

func (lib *Library) cylinderCrosses(from, to spatial.Point, body spatial.Cylinder, box spatial.Box) bool {
	hit, _, _ := lib.cylinderCross.Call(uintptr(unsafe.Pointer(&from)), uintptr(unsafe.Pointer(&to)), uintptr(body.Radius),
		uintptr(body.Height), uintptr(unsafe.Pointer(&box)))
	return hit != 0
}
