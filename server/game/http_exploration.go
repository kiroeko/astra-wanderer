package game

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type passagePlayer struct {
	Character string `json:"character_id"`
}

func (s *Service) RegisterExplorationRoutes(a GameplayRoutes) {
	a.Public("GET /v1/exploration/maps/{map}/{revision}/collision/{x}/{z}/{offset}", s.groundCollision)
	a.Public("GET /v1/exploration/maps/{map}/{revision}/scenes", s.sceneIndex)
	a.ProtectRoom("GET /v1/rooms/{room}/exploration", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room := r.PathValue("room")
		status, err := s.explorationStatus(r.Context(), room, user, r.URL.Query().Get("character_id"))
		return httpjson.OK(w, status, err)
	})
	a.ProtectRoom("POST /v1/rooms/{room}/loot/{drop}/pickup", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room := r.PathValue("room")
		var input struct {
			Character string `json:"character_id"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) || !keys.Valid(r.PathValue("drop"), 64) {
			return postgres.ErrInvalid
		}
		receipt, err := s.collect(r.Context(), room, user, input.Character, r.PathValue("drop"))
		return httpjson.OK(w, receipt, err)
	})
	a.ProtectRoom("POST /v1/rooms/{room}/loot-intents/{request}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room, request := r.PathValue("room"), r.PathValue("request")
		var input pickupIntentInput
		if !keys.Valid(request, 96) || httpjson.Read(w, r, &input) != nil || !input.valid() {
			return postgres.ErrInvalid
		}
		return httpjson.OK(w, struct{}{}, s.preparePickupIntent(r.Context(), room, user, request, input))
	})
	a.ProtectRoom("POST /v1/rooms/{room}/loot-intents/{request}/pickup", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room, request := r.PathValue("room"), r.PathValue("request")
		var input struct {
			Character string `json:"character_id"`
		}
		if !keys.Valid(request, 96) || httpjson.Read(w, r, &input) != nil || !keys.Valid(input.Character, 64) {
			return postgres.ErrInvalid
		}
		resolution, err := s.resolvePickupIntent(r.Context(), room, user, input.Character, request)
		return httpjson.OK(w, resolution, err)
	})
	a.ProtectRoom("POST /v1/rooms/{room}/collections/{node}/claim", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room, node := r.PathValue("room"), r.PathValue("node")
		var input struct {
			Character  string `json:"character_id"`
			Generation int64  `json:"generation"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) ||
			!keys.Valid(node, 64) || input.Generation < 1 {
			return postgres.ErrInvalid
		}
		receipt, err := s.claimCollection(r.Context(), room, user, input.Character, node, input.Generation)
		return httpjson.OK(w, receipt, err)
	})
	a.Protect("POST /v1/rooms/{room}/portals/{portal}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room, portal, request := r.PathValue("room"), r.PathValue("portal"), r.Header.Get("Idempotency-Key")
		var input passagePlayer
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		if _, forwarded, err := s.routePassage(w, r, a, user, portal, input); forwarded || err != nil {
			return err
		}
		grant, err := s.traverse(r.Context(), room, user, input.Character, portal, request)
		return httpjson.OK(w, grant, err)
	})
}

func (s *Service) routePassage(w http.ResponseWriter, r *http.Request, routes GameplayRoutes, user identity.Identity,
	key string, input passagePlayer) (string, bool, error) {
	if s.Passages == nil {
		return "", false, postgres.ErrNotFound
	}
	host, err := s.Passages.PassageRoute(r.Context(), r.PathValue("room"), user, input.Character, key, r.Header.Get("Idempotency-Key"))
	if err != nil {
		return "", false, err
	}
	// Keep the original source room in the forwarded URL so a repeated
	// request can resolve the original transition receipt.
	body, err := json.Marshal(input)
	if err != nil {
		return "", false, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	forwarded, err := routes.RouteRoom(w, r, host)
	return host, forwarded, err
}

func (s *Service) sceneIndex(w http.ResponseWriter, r *http.Request) error {
	layout := s.layouts[r.PathValue("map")]
	if layout == nil {
		return postgres.ErrNotFound
	}
	index, found := layout.SceneIndex(r.PathValue("revision"))
	if !found {
		return postgres.ErrNotFound
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	return httpjson.OK(w, index, nil)
}

func (s *Service) groundCollision(w http.ResponseWriter, r *http.Request) error {
	layout := s.layouts[r.PathValue("map")]
	if layout == nil {
		return postgres.ErrNotFound
	}
	x, xErr := strconv.ParseInt(r.PathValue("x"), 10, 32)
	z, zErr := strconv.ParseInt(r.PathValue("z"), 10, 32)
	offset, offsetErr := strconv.ParseInt(r.PathValue("offset"), 10, 32)
	if xErr != nil || zErr != nil || offsetErr != nil {
		return postgres.ErrInvalid
	}
	page, found := layout.GroundCollision(r.PathValue("revision"), x, z, int(offset))
	if !found {
		return postgres.ErrNotFound
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	return httpjson.OK(w, page, nil)
}
