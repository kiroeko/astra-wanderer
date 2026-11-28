package game

import (
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

// Service wires this game's persistent operations to its host and content catalog.
type Service struct {
	Store   *backend.Store
	Rooms   *backend.Rooms
	Layouts map[string]*exploration.Layout
	metrics operationMetrics
}
