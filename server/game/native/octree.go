//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"errors"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
)

type octreeEntry struct {
	bounds spatial.Box
	id     uint32
}

type octree struct {
	lib    *Library
	handle uintptr
}

func (lib *Library) openOctree(root spatial.Box, entries []octreeEntry) (octree, error) {
	handle := lib.makeOctree(&root, entries)
	if handle == 0 {
		return octree{}, errors.New("cannot build spatial octree")
	}
	return octree{lib: lib, handle: handle}, nil
}

func (t *octree) close() {
	if t.handle != 0 {
		t.lib.freeOctree(t.handle)
		t.handle = 0
	}
}

// Callers own their scratch storage. The same tree can serve concurrent readers.
func (t octree) query(bounds spatial.Box, scratch []uint32) []uint32 {
	scratch = scratch[:cap(scratch)]
	count := t.lib.queryOctree(t.handle, &bounds, scratch)
	if count > len(scratch) {
		scratch = make([]uint32, count)
		t.lib.queryOctree(t.handle, &bounds, scratch)
	}
	return scratch[:count]
}
