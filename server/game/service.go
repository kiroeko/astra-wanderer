package game

import (
	"sync/atomic"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

// Service wires this game's persistent operations to its host and content catalog.
type Service struct {
	Store             *backend.Store
	Rooms             *backend.Rooms
	Layouts           map[string]*exploration.Layout
	Growth            GrowthRules
	ProjectileActions map[string][]uint32
	metrics           operationMetrics
	settlementRooms   atomic.Pointer[backend.Rooms]
}

// BindRooms publishes the authority to the already-running effect worker.
// The HTTP service is assembled before accepting requests.
func (s *Service) BindRooms(rooms *backend.Rooms) {
	s.Rooms = rooms
	s.settlementRooms.Store(rooms)
}
