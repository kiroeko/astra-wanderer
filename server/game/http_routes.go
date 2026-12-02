package game

import (
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
)

// PlayerRoutes registers endpoints that require a game session.
type PlayerRoutes interface {
	Protect(pattern string, handler httpapi.AccountEndpoint)
}

// RoomRoutes registers endpoints that require a game session and must run on
// the host holding the room named in the path.
type RoomRoutes interface {
	ProtectRoom(pattern string, handler httpapi.AccountEndpoint)
}

// GameplayRoutes also supports public resources and portals whose retry can
// be routed to a different host than the room in the original request.
type GameplayRoutes interface {
	PlayerRoutes
	RoomRoutes
	Public(pattern string, handler func(http.ResponseWriter, *http.Request) error)
	RouteRoom(w http.ResponseWriter, r *http.Request, room string) (bool, error)
}

func (s *Service) RegisterRoutes(routes GameplayRoutes) {
	s.registerPlayerSave(routes)
	s.registerInventory(routes)
	s.registerStamina(routes)
	s.registerProfiles(routes)
	s.registerWorldVisits(routes)
	s.registerActivities(routes)
	s.registerDungeonParties(routes)
	s.registerDungeonRewards(routes)
	s.registerBossRewards(routes)
	s.registerFormations(routes)
	s.registerShop(routes)
	s.registerQuests(routes)
	s.registerPlayerObjectives(routes)
	s.registerRevival(routes)
	s.RegisterFarmRoutes(routes)
	s.RegisterExplorationRoutes(routes)
	s.RegisterWorldObjectRoutes(routes)
	s.registerHomeFurniture(routes)
	s.RegisterGrowthRoutes(routes)
	routes.ProtectRoom("POST /v1/rooms/{room}/character-growth", s.roomGrowth)
}
