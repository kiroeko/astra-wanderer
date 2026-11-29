package game

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func (s *Service) RegisterExplorationRoutes(a *backend.API) {
	a.Public("GET /v1/exploration/maps/{map}/{revision}/collision/{x}/{z}/{offset}", s.groundCollision)
	a.Protect("GET /v1/rooms/{room}/exploration", func(w http.ResponseWriter, r *http.Request, user backend.Identity) error {
		room := r.PathValue("room")
		if forwarded, err := a.RouteRoom(w, r, room); forwarded || err != nil {
			return err
		}
		status, err := s.explorationStatus(r.Context(), room, user, r.URL.Query().Get("character_id"))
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
		receipt, err := s.collect(r.Context(), room, user, input.Character, r.PathValue("drop"))
		return backend.Respond(w, receipt, err)
	})
	a.Protect("POST /v1/rooms/{room}/loot-intents/{request}", func(w http.ResponseWriter, r *http.Request, user backend.Identity) error {
		room, request := r.PathValue("room"), r.PathValue("request")
		if forwarded, err := a.RouteRoom(w, r, room); forwarded || err != nil {
			return err
		}
		var input pickupIntentInput
		if !backend.ValidKey(request, 96) || backend.ReadJSON(w, r, &input) != nil || !input.valid() {
			return backend.ErrInvalid
		}
		return backend.Respond(w, struct{}{}, s.preparePickupIntent(r.Context(), room, user, request, input))
	})
	a.Protect("POST /v1/rooms/{room}/loot-intents/{request}/pickup", func(w http.ResponseWriter, r *http.Request, user backend.Identity) error {
		room, request := r.PathValue("room"), r.PathValue("request")
		if forwarded, err := a.RouteRoom(w, r, room); forwarded || err != nil {
			return err
		}
		var input struct {
			Character string `json:"character_id"`
		}
		if !backend.ValidKey(request, 96) || backend.ReadJSON(w, r, &input) != nil || !backend.ValidKey(input.Character, 64) {
			return backend.ErrInvalid
		}
		resolution, err := s.resolvePickupIntent(r.Context(), room, user, input.Character, request)
		return backend.Respond(w, resolution, err)
	})
	a.Protect("POST /v1/rooms/{room}/collections/{node}/claim", func(w http.ResponseWriter, r *http.Request, user backend.Identity) error {
		room, node := r.PathValue("room"), r.PathValue("node")
		if forwarded, err := a.RouteRoom(w, r, room); forwarded || err != nil {
			return err
		}
		var input struct {
			Character  string `json:"character_id"`
			Generation int64  `json:"generation"`
		}
		if err := backend.ReadJSON(w, r, &input); err != nil || !backend.ValidKey(input.Character, 64) ||
			!backend.ValidKey(node, 64) || input.Generation < 1 {
			return backend.ErrInvalid
		}
		receipt, err := s.claimCollection(r.Context(), room, user, input.Character, node, input.Generation)
		return backend.Respond(w, receipt, err)
	})
	a.Protect("POST /v1/rooms/{room}/portals/{portal}", func(w http.ResponseWriter, r *http.Request, user backend.Identity) error {
		room, portal, request := r.PathValue("room"), r.PathValue("portal"), r.Header.Get("Idempotency-Key")
		var input struct {
			Character string `json:"character_id"`
		}
		if err := backend.ReadJSON(w, r, &input); err != nil {
			return err
		}
		hostRoom, err := s.Rooms.PassageRoute(r.Context(), room, user, input.Character, portal, request)
		if err != nil {
			return err
		}
		// Forward the validated body to the authoritative host. Keep the
		// original source room in the URL for request identity and replay.
		body, err := json.Marshal(input)
		if err != nil {
			return err
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		if forwarded, err := a.RouteRoom(w, r, hostRoom); forwarded || err != nil {
			return err
		}
		grant, err := s.traverse(r.Context(), room, user, input.Character, portal, request)
		return backend.Respond(w, grant, err)
	})
}

func (s *Service) groundCollision(w http.ResponseWriter, r *http.Request) error {
	layout := s.Layouts[r.PathValue("map")]
	if layout == nil {
		return backend.ErrNotFound
	}
	x, xErr := strconv.ParseInt(r.PathValue("x"), 10, 32)
	z, zErr := strconv.ParseInt(r.PathValue("z"), 10, 32)
	offset, offsetErr := strconv.ParseInt(r.PathValue("offset"), 10, 32)
	if xErr != nil || zErr != nil || offsetErr != nil {
		return backend.ErrInvalid
	}
	page, found := layout.GroundCollision(r.PathValue("revision"), x, z, int(offset))
	if !found {
		return backend.ErrNotFound
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	return backend.Respond(w, page, nil)
}
