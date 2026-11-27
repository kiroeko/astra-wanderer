package backend

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	netcode "github.com/kiroeko/astra-wanderer/server"
)

const clusterHeader = "X-Astra-Host-Key"

func (d *roomDirectory) authenticated(r *http.Request) bool {
	signed, err := hex.DecodeString(r.Header.Get(clusterHeader))
	return err == nil && subtle.ConstantTimeCompare(signed, d.key[:]) == 1
}

func (d *roomDirectory) request(ctx context.Context, node Node, method, path string, body io.Reader) (*http.Request, error) {
	if !validHostOrigin(node.API) {
		return nil, errHostUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, method, node.API+path, body)
	if err == nil {
		req.Header.Set(clusterHeader, hex.EncodeToString(d.key[:]))
	}
	return req, err
}

// The client keeps using one HTTP origin. Only the configured game hosts
// receive forwarded requests, and downstream handlers recheck permissions.
func (a *API) forward(w http.ResponseWriter, r *http.Request, node Node) error {
	d := a.rooms.directory
	if d.authenticated(r) {
		return errHostUnavailable
	}
	req, err := d.request(r.Context(), node, r.Method, r.URL.RequestURI(), r.Body)
	if err != nil {
		return err
	}
	req.ContentLength = r.ContentLength
	for _, header := range []string{"Authorization", "Content-Type", "Idempotency-Key"} {
		if value := r.Header.Get(header); value != "" {
			req.Header.Set(header, value)
		}
	}
	response, err := d.client.Do(req)
	if err != nil {
		a.logger.Warn("Room host request failed", "node", node.ID, "error", err)
		return errHostUnavailable
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		return errHostUnavailable
	}
	for _, header := range []string{"Content-Type", "Retry-After"} {
		if value := response.Header.Get(header); value != "" {
			w.Header().Set(header, value)
		}
	}
	w.WriteHeader(response.StatusCode)
	if _, err := io.Copy(w, response.Body); err != nil {
		a.logger.Warn("Room host response interrupted", "node", node.ID, "error", err)
	}
	return nil
}

func (a *API) routeRoom(w http.ResponseWriter, r *http.Request, room string) (bool, error) {
	if a.rooms.directory == nil {
		return false, nil
	}
	if _, err := a.rooms.Get(room); err == nil {
		return false, nil
	}
	view, err := a.rooms.lookup(r.Context(), room)
	if err != nil || view.Node.ID == a.rooms.node.ID {
		return false, err
	}
	return true, a.forward(w, r, view.Node)
}

func (a *API) routeHost(w http.ResponseWriter, r *http.Request, host string) (bool, error) {
	if host == "" || host == a.rooms.node.ID {
		return false, nil
	}
	if a.rooms.directory == nil || !validKey(host, 64) {
		return false, ErrInvalid
	}
	node, err := a.rooms.directory.host(r.Context(), host)
	if err != nil {
		return false, err
	}
	return true, a.forward(w, r, node)
}

func (a *API) routeLobby(w http.ResponseWriter, r *http.Request) (bool, error) {
	if a.rooms.directory == nil {
		return false, nil
	}
	return a.routeHost(w, r, a.rooms.directory.lobby)
}

type remotePartyAdmission struct {
	Mode    string         `json:"mode"`
	Members []admissionRef `json:"members"`
}

type admissionRef struct {
	Account   string `json:"account_id"`
	Character string `json:"character_id"`
}

func (a *API) registerHostRoutes() {
	d := a.rooms.directory
	if d == nil {
		return
	}
	a.handle("POST /internal/v1/rooms/{room}/reservations", func(w http.ResponseWriter, r *http.Request) error {
		if !d.authenticated(r) {
			return ErrForbidden
		}
		view, err := a.rooms.Get(r.PathValue("room"))
		if err != nil {
			return err
		}
		var input remotePartyAdmission
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		if input.Mode != view.Mode || len(input.Members) < 1 || len(input.Members) > view.Capacity {
			return ErrInvalid
		}
		members := make([]Character, 0, len(input.Members))
		for _, ref := range input.Members {
			member, err := a.store.Character(r.Context(), ref.Account, ref.Character)
			if err != nil {
				return err
			}
			members = append(members, member)
		}
		grants, err := a.rooms.Reserve(r.Context(), view.ID, members)
		return respond(w, grants, err)
	})
}

func (r *Rooms) reserveMatch(ctx context.Context, room RoomView, characters []Character) ([]JoinGrant, error) {
	if room.Node.ID == r.node.ID {
		return r.Reserve(ctx, room.ID, characters)
	}
	d := r.directory
	if d == nil {
		return nil, errHostUnavailable
	}
	members := make([]admissionRef, 0, len(characters))
	for _, character := range characters {
		members = append(members, admissionRef{Account: character.AccountID, Character: character.ID})
	}
	body, err := json.Marshal(remotePartyAdmission{Mode: room.Mode, Members: members})
	if err != nil {
		return nil, err
	}
	req, err := d.request(ctx, room.Node, http.MethodPost, "/internal/v1/rooms/"+room.ID+"/reservations", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := d.client.Do(req)
	if err != nil {
		return nil, errors.Join(errHostUnavailable, err)
	}
	defer res.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusOK {
		var failure struct{ Code string }
		if err := decoder.Decode(&failure); err != nil {
			return nil, errHostUnavailable
		}
		return nil, roomRoutingError(failure.Code)
	}
	var grants []JoinGrant
	if err := decoder.Decode(&grants); err != nil || len(grants) != len(characters) {
		return nil, errHostUnavailable
	}
	for i, grant := range grants {
		if grant.Character != characters[i].ID || grant.Room.ID != room.ID || grant.Room.Node.ID != room.Node.ID {
			return nil, errHostUnavailable
		}
	}
	return grants, nil
}

func roomRoutingError(code string) error {
	switch code {
	case "invalid":
		return ErrInvalid
	case "not_found":
		return ErrNotFound
	case "forbidden":
		return ErrForbidden
	case "conflict":
		return ErrConflict
	case "room_full":
		return netcode.ErrRoomFull
	case "room_closed":
		return netcode.ErrRoomClosed
	case "room_locked":
		return netcode.ErrRoomLocked
	case "busy":
		return netcode.ErrRoomBusy
	default:
		return errHostUnavailable
	}
}
