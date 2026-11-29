package rooms

import (
	"context"
	"errors"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type Forward = func(http.ResponseWriter, *http.Request, string) (bool, error)

func RegisterCreation(player httpapi.Player, create func(context.Context, string, directory.CreateRoom, string) (directory.RoomView, error)) error {
	if player == nil || create == nil {
		return errors.New("room creation requires player authentication and a room creator")
	}
	player("POST /v1/rooms", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input directory.CreateRoom
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		if input.Personal {
			return httpjson.ErrInvalid
		}
		view, err := create(r.Context(), user.ID, input, r.Header.Get("Idempotency-Key"))
		if err == nil {
			httpjson.Write(w, http.StatusCreated, view)
		}
		return err
	})
	return nil
}

// Seats must authorize the identity against the requested participant in both
// paths. A host can omit forwarding when it owns every room it serves.
type Seats interface {
	Reserve(ctx context.Context, user identity.Identity, room, participant string) (admission.Grant, error)
	Leave(ctx context.Context, user identity.Identity, room, participant string) error
}

func RegisterSeats(player httpapi.Player, seats Seats, forward Forward) error {
	if player == nil || seats == nil {
		return errors.New("room seats require player authentication and a seat service")
	}
	player("POST /v1/rooms/{room}/reservations", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room := r.PathValue("room")
		if forward != nil {
			if sent, err := forward(w, r, room); sent || err != nil {
				return err
			}
		}
		var input struct {
			Character string `json:"character_id"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		grant, err := seats.Reserve(r.Context(), user, room, input.Character)
		if err == nil {
			httpjson.Write(w, http.StatusCreated, grant)
		}
		return err
	})
	player("DELETE /v1/rooms/{room}/members/{character}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room := r.PathValue("room")
		if forward != nil {
			if sent, err := forward(w, r, room); sent || err != nil {
				return err
			}
		}
		return httpjson.NoContent(w, seats.Leave(r.Context(), user, room, r.PathValue("character")))
	})
	return nil
}

func RegisterClose(player httpapi.Player, closeRoom func(ctx context.Context, room, owner string) error, forward Forward) error {
	if player == nil || closeRoom == nil {
		return errors.New("room close requires player authentication and a room closer")
	}
	player("DELETE /v1/rooms/{room}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room := r.PathValue("room")
		if forward != nil {
			if sent, err := forward(w, r, room); sent || err != nil {
				return err
			}
		}
		return httpjson.NoContent(w, closeRoom(r.Context(), room, user.ID))
	})
	return nil
}

func RegisterReconnect(player httpapi.Player, locate func(ctx context.Context, user identity.Identity, room, participant string) (admission.SeatLocation, error)) error {
	if player == nil || locate == nil {
		return errors.New("room reconnect requires player authentication and a seat locator")
	}
	player("GET /v1/rooms/{room}/members/{character}/reconnect", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		room, participant := r.PathValue("room"), r.PathValue("character")
		if r.URL.RawQuery != "" || !keys.Valid(room, 64) || !keys.Valid(participant, 64) {
			return httpjson.ErrInvalid
		}
		w.Header().Set("Cache-Control", "no-store")
		location, err := locate(r.Context(), user, room, participant)
		return httpjson.OK(w, location, err)
	})
	return nil
}

type Joiner interface {
	JoinExisting(context.Context, identity.Identity, string, directory.JoinRoomFilter) (admission.Grant, error)
	JoinOrCreate(context.Context, identity.Identity, string, directory.JoinRoomFilter, string) (admission.Grant, error)
}

func RegisterJoin(player httpapi.Player, joiner Joiner) error {
	if player == nil || joiner == nil {
		return errors.New("room join requires player authentication and a room selector")
	}
	player("POST /v1/rooms/join", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			directory.JoinRoomFilter
			Character string `json:"character_id"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) {
			return httpjson.ErrInvalid
		}
		grant, err := joiner.JoinExisting(r.Context(), user, input.Character, input.JoinRoomFilter)
		if err == nil {
			httpjson.Write(w, http.StatusCreated, grant)
		}
		return err
	})
	player("POST /v1/rooms/join-or-create", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			directory.JoinRoomFilter
			Character string `json:"character_id"`
			Name      string `json:"name"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) {
			return httpjson.ErrInvalid
		}
		grant, err := joiner.JoinOrCreate(r.Context(), user, input.Character, input.JoinRoomFilter, input.Name)
		if err == nil {
			httpjson.Write(w, http.StatusCreated, grant)
		}
		return err
	})
	return nil
}
