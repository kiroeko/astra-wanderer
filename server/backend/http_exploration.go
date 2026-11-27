package backend

import "net/http"

func (a *API) registerExplorationRoutes() {
	a.protect("GET /v1/rooms/{room}/exploration", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		room := r.PathValue("room")
		if forwarded, err := a.routeRoom(w, r, room); forwarded || err != nil {
			return err
		}
		status, err := a.rooms.explorationStatus(r.Context(), room, user.ID, r.URL.Query().Get("character_id"))
		return respond(w, status, err)
	})
	a.protect("POST /v1/rooms/{room}/loot/{drop}/pickup", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		room := r.PathValue("room")
		if forwarded, err := a.routeRoom(w, r, room); forwarded || err != nil {
			return err
		}
		var input struct {
			Character string `json:"character_id"`
		}
		if err := readJSON(w, r, &input); err != nil || !validKey(input.Character, 64) || !validKey(r.PathValue("drop"), 64) {
			return ErrInvalid
		}
		receipt, err := a.rooms.collect(r.Context(), room, user.ID, input.Character, r.PathValue("drop"))
		return respond(w, receipt, err)
	})
	a.protect("POST /v1/rooms/{room}/portals/{portal}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		room := r.PathValue("room")
		if forwarded, err := a.routeRoom(w, r, room); forwarded || err != nil {
			return err
		}
		var input struct {
			Character string `json:"character_id"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		grant, err := a.rooms.traverse(r.Context(), room, user.ID, input.Character, r.PathValue("portal"), r.Header.Get("Idempotency-Key"))
		return respond(w, grant, err)
	})
}
