package game

import (
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func (s *Service) RegisterExplorationRoutes(a *backend.API) {
	a.Protect("GET /v1/rooms/{room}/exploration", func(w http.ResponseWriter, r *http.Request, user backend.Identity) error {
		room := r.PathValue("room")
		if forwarded, err := a.RouteRoom(w, r, room); forwarded || err != nil {
			return err
		}
		status, err := s.explorationStatus(r.Context(), room, user.ID, r.URL.Query().Get("character_id"))
		return backend.Respond(w, status, err)
	})
	a.Protect("POST /v1/rooms/{room}/loot/{drop}/pickup", func(w http.ResponseWriter, r *http.Request, user backend.Identity) error {
		room := r.PathValue("room")
		if forwarded, err := a.RouteRoom(w, r, room); forwarded || err != nil {
			return err
		}
		var input struct {
			Character string `json:"character_id"`
		}
		if err := backend.ReadJSON(w, r, &input); err != nil || !backend.ValidKey(input.Character, 64) || !backend.ValidKey(r.PathValue("drop"), 64) {
			return backend.ErrInvalid
		}
		receipt, err := s.collect(r.Context(), room, user.ID, input.Character, r.PathValue("drop"))
		return backend.Respond(w, receipt, err)
	})
	a.Protect("POST /v1/rooms/{room}/portals/{portal}", func(w http.ResponseWriter, r *http.Request, user backend.Identity) error {
		room := r.PathValue("room")
		if forwarded, err := a.RouteRoom(w, r, room); forwarded || err != nil {
			return err
		}
		var input struct {
			Character string `json:"character_id"`
		}
		if err := backend.ReadJSON(w, r, &input); err != nil {
			return err
		}
		grant, err := s.traverse(r.Context(), room, user.ID, input.Character, r.PathValue("portal"), r.Header.Get("Idempotency-Key"))
		return backend.Respond(w, grant, err)
	})
}
