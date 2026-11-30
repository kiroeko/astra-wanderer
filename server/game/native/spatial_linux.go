//go:build cgo && (amd64 || arm64)

package native

/*
#include "bridge/astra_sim_bridge.h"

static uintptr_t make_octree(void* fn, const AstraSpatialBox* root, const AstraOctreeEntry* entries, uint32_t count) {
	return (uintptr_t)((__typeof__(&astra_octree_create))fn)(root, entries, count);
}
static void free_octree(void* fn, uintptr_t tree) {
	((__typeof__(&astra_octree_destroy))fn)((void*)tree);
}
static uint32_t query_octree(void* fn, uintptr_t tree, const AstraSpatialBox* bounds, uint32_t* ids, uint32_t count) {
	return ((__typeof__(&astra_octree_query))fn)((void*)tree, bounds, ids, count);
}
static uint32_t overlaps(void* fn, const AstraSpatialPoint* feet, int32_t radius, int32_t height, const AstraSpatialBox* box) {
	return ((__typeof__(&astra_cylinder_overlaps_box))fn)(feet, radius, height, box);
}

static uint32_t crosses(void* fn, const AstraSpatialPoint* from, const AstraSpatialPoint* to,
	int32_t radius, int32_t height, const AstraSpatialBox* box) {
	return ((__typeof__(&astra_cylinder_crosses_region))fn)(from, to, radius, height, box);
}
*/
import "C"

import (
	"unsafe"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
)

func (lib *Library) makeOctree(root *spatial.Box, entries []octreeEntry) uintptr {
	return uintptr(C.make_octree(lib.octreeCreate, (*C.AstraSpatialBox)(unsafe.Pointer(root)),
		(*C.AstraOctreeEntry)(unsafe.Pointer(unsafe.SliceData(entries))), C.uint32_t(len(entries))))
}

func (lib *Library) freeOctree(handle uintptr) { C.free_octree(lib.octreeDestroy, C.uintptr_t(handle)) }

func (lib *Library) queryOctree(handle uintptr, bounds *spatial.Box, ids []uint32) int {
	return int(C.query_octree(lib.octreeQuery, C.uintptr_t(handle), (*C.AstraSpatialBox)(unsafe.Pointer(bounds)),
		(*C.uint32_t)(unsafe.Pointer(unsafe.SliceData(ids))), C.uint32_t(len(ids))))
}

func (lib *Library) cylinderOverlaps(feet spatial.Point, body spatial.Cylinder, box spatial.Box) bool {
	return C.overlaps(lib.cylinderHit, (*C.AstraSpatialPoint)(unsafe.Pointer(&feet)),
		C.int32_t(body.Radius), C.int32_t(body.Height), (*C.AstraSpatialBox)(unsafe.Pointer(&box))) != 0
}

func (lib *Library) cylinderCrosses(from, to spatial.Point, body spatial.Cylinder, box spatial.Box) bool {
	return C.crosses(lib.cylinderCross, (*C.AstraSpatialPoint)(unsafe.Pointer(&from)), (*C.AstraSpatialPoint)(unsafe.Pointer(&to)),
		C.int32_t(body.Radius), C.int32_t(body.Height), (*C.AstraSpatialBox)(unsafe.Pointer(&box))) != 0
}
