package exploration

import "github.com/kiroeko/astra-wanderer/server/platform/core/netcode"

// GroundCollisionPageSize bounds each response independently of map size and
// how many shapes intersect a single cell.
const GroundCollisionPageSize = 512

type GroundCollisionPage struct {
	Map        string             `json:"map"`
	Revision   string             `json:"revision"`
	X          int64              `json:"x"`
	Z          int64              `json:"z"`
	Offset     int                `json:"offset"`
	NextOffset int                `json:"next_offset,omitempty"`
	Blockers   []CollisionBlocker `json:"blockers"`
}

// GroundCollision serves authored layer zero only. Occupancy, mechanisms, loot
// and all other per-room state remain on their own authority paths.
func (m *Layout) GroundCollision(revision string, x, z int64, offset int) (GroundCollisionPage, bool) {
	var page GroundCollisionPage
	c := m.collision
	if c == nil || revision != c.groundRevision || offset < 0 || offset%GroundCollisionPageSize != 0 {
		return page, false
	}
	cell := netcode.ChunkID{X: x, Z: z}
	if !c.ChunkExists(cell) {
		return page, false
	}
	indices := c.layers[0].blockers[cell]
	if offset != 0 && offset >= len(indices) {
		return page, false
	}
	end := min(offset+GroundCollisionPageSize, len(indices))
	page = GroundCollisionPage{Map: m.Key, Revision: revision, X: x, Z: z, Offset: offset,
		Blockers: make([]CollisionBlocker, 0, end-offset)}
	for _, index := range indices[offset:end] {
		page.Blockers = append(page.Blockers, c.blockers[index])
	}
	if end < len(indices) {
		page.NextOffset = end
	}
	return page, true
}
