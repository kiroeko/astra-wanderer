package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const clusterHeader = "X-Astra-Host-Key"
const roomJoinCandidatePath = "/internal/v1/rooms/join-candidate"
const incompatibleRoomCandidateCode = "candidate_mode_mismatch"

var errIncompatibleRoomCandidate = &HTTPError{
	Status: http.StatusConflict, Code: incompatibleRoomCandidateCode, Message: "candidate host uses a different mode fingerprint",
}

func (d *roomDirectory) authenticated(r *http.Request) bool {
	signed, err := hex.DecodeString(r.Header.Get(clusterHeader))
	return err == nil && subtle.ConstantTimeCompare(signed, d.key[:]) == 1
}

func (d *roomDirectory) request(ctx context.Context, node roomdirectory.Node, method, path string, body io.Reader) (*http.Request, error) {
	if !validHostOrigin(node.API) {
		return nil, roomdirectory.ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, method, node.API+path, body)
	if err == nil {
		req.Header.Set(clusterHeader, hex.EncodeToString(d.key[:]))
	}
	return req, err
}

// The client keeps using one HTTP origin. Only the configured game hosts
// receive forwarded requests, and downstream handlers recheck permissions.
func (a *API) forward(w http.ResponseWriter, r *http.Request, node roomdirectory.Node) error {
	d := a.rooms.directory
	if d.authenticated(r) {
		return roomdirectory.ErrUnavailable
	}
	var body io.Reader
	if r.Body != nil && r.Body != http.NoBody {
		// Finish reading the bounded request before dialing. The transport can
		// close its body immediately on failure, leaving an unread client POST.
		encoded, err := io.ReadAll(limitHTTPRequestBody(w, r, maxJSONBodyBytes))
		if err != nil {
			return ErrInvalid
		}
		body = bytes.NewReader(encoded)
	}
	req, err := d.request(r.Context(), node, r.Method, r.URL.RequestURI(), body)
	if err != nil {
		return err
	}
	// Preserve the existing transport replay policy for forwarded mutations.
	req.GetBody = nil
	for _, header := range []string{"Authorization", "Content-Type", "Idempotency-Key", clientReleaseHeader} {
		if value := r.Header.Get(header); value != "" {
			req.Header.Set(header, value)
		}
	}
	response, err := d.client.Do(req)
	if err != nil {
		a.logger.Warn("Room host request failed", "node", node.ID, "error", err)
		return roomdirectory.ErrUnavailable
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		return roomdirectory.ErrUnavailable
	}
	for _, header := range []string{"Content-Type", "Content-Disposition", "Retry-After"} {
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

func (a *API) RouteRoom(w http.ResponseWriter, r *http.Request, room string) (bool, error) {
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
	if a.rooms.directory == nil || !ValidKey(host, 64) {
		return false, ErrInvalid
	}
	node, err := a.rooms.directory.projection().Host(r.Context(), host)
	if err != nil {
		return false, err
	}
	return true, a.forward(w, r, node)
}

type remotePartyAdmission struct {
	Mode            string               `json:"mode"`
	ModeFingerprint string               `json:"mode_fingerprint,omitempty"`
	Members         []admission.Member   `json:"members"`
	MatchBatch      string               `json:"match_batch,omitempty"`
	Prepared        json.RawMessage      `json:"prepared,omitempty"`
	Filter          *JoinRoomFilter      `json:"filter,omitempty"`
	Personal        *personalReservation `json:"personal,omitempty"`
}

type remoteJoinCandidate struct {
	Member          admission.Member `json:"member"`
	Filter          JoinRoomFilter   `json:"filter"`
	ModeFingerprint string           `json:"mode_fingerprint,omitempty"`
}

type remoteRoomAllocation struct {
	Owner           string                   `json:"owner"`
	Request         roomdirectory.CreateRoom `json:"request"`
	RequestID       string                   `json:"request_id"`
	Match           bool                     `json:"match"`
	Parent          string                   `json:"parent,omitempty"`
	JoinFilterKey   string                   `json:"join_filter_key,omitempty"`
	ActivitySeats   int                      `json:"activity_seats,omitempty"`
	ModeFingerprint string                   `json:"mode_fingerprint,omitempty"`
}

func (a *API) registerHostRoutes() {
	d := a.rooms.directory
	if d == nil || !a.rooms.node.Role.AllowsRooms() {
		return
	}
	a.registerRoomChatPresenceRoute(d)
	a.registerAccountRoomCleanupRoute(d)
	a.registerRoomAccessCleanup(d)
	a.handle("POST /internal/v1/rooms", func(w http.ResponseWriter, r *http.Request) error {
		if !d.authenticated(r) {
			return ErrForbidden
		}
		var input remoteRoomAllocation
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		if !ValidKey(input.Owner, 64) || input.Parent == "" && !ValidKey(input.RequestID, 96) ||
			input.Parent != "" && (!ValidKey(input.Parent, 64) || !input.Request.Unlisted || input.Match || input.RequestID != "") {
			return ErrInvalid
		}
		if _, enabled := a.rooms.modes[input.Request.Mode]; !enabled ||
			a.rooms.roomModeFingerprint(input.Request.Mode) != input.ModeFingerprint {
			// An endpoint can be replaced after it was selected. Let the entry try another host.
			return netcode.ErrRoomLocked
		}
		room, err := a.rooms.createRoom(r.Context(), input.Owner, input.Request, input.RequestID, input.Match,
			input.Parent, input.JoinFilterKey, activityAllocation{seats: input.ActivitySeats})
		return Respond(w, room, err)
	})
	a.handle("DELETE /internal/v1/rooms/{room}", func(w http.ResponseWriter, r *http.Request) error {
		if !d.authenticated(r) {
			return ErrForbidden
		}
		return emptyResponse(w, a.rooms.forceClose(r.Context(), r.PathValue("room")))
	})
	a.handle("DELETE /internal/v1/rooms/{room}/personal-members/{character}/{world}", func(w http.ResponseWriter, r *http.Request) error {
		if !d.authenticated(r) {
			return ErrForbidden
		}
		return emptyResponse(w, a.rooms.leaveCancelledPersonalSeat(r.Context(), r.PathValue("room"), r.PathValue("character"), r.PathValue("world")))
	})
	a.handle("GET /internal/v1/rooms/{room}/connected/{character}", func(w http.ResponseWriter, r *http.Request) error {
		if !d.authenticated(r) || !a.rooms.connectedTo(r.PathValue("room"), r.PathValue("character")) {
			return ErrForbidden
		}
		return Respond(w, struct{}{}, nil)
	})
	a.handle("POST "+roomJoinCandidatePath, func(w http.ResponseWriter, r *http.Request) error {
		if !d.authenticated(r) {
			return ErrForbidden
		}
		var input remoteJoinCandidate
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		mode, enabled := a.rooms.modes[input.Filter.Mode]
		if !enabled || mode.Parent != "" || !mode.validLabels(input.Filter.Labels) {
			return ErrNotFound // The entry may use a different mode catalog.
		}
		if d.modeFingerprints[input.Filter.Mode] != input.ModeFingerprint {
			return errIncompatibleRoomCandidate
		}
		if !ValidKey(input.Member.Account, 64) || !ValidKey(input.Member.Character, 64) {
			return ErrInvalid
		}
		member, err := a.store.Character(r.Context(), input.Member.Account, input.Member.Character)
		if err != nil {
			return err
		}
		member.roomAccess = input.Member.RoomAccess
		grant, err := a.rooms.reserveLocalJoinCandidate(r.Context(), member, input.Filter)
		return Respond(w, grant, err)
	})
	a.handle("POST /internal/v1/rooms/{room}/reservations", func(w http.ResponseWriter, r *http.Request) error {
		if !d.authenticated(r) {
			return ErrForbidden
		}
		view, err := a.rooms.Get(r.PathValue("room"))
		if err != nil {
			return err
		}
		var input remotePartyAdmission
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		mode := a.rooms.modes[view.Mode]
		if input.Mode != view.Mode || len(input.Members) < 1 || len(input.Members) > mode.Options.Config.MaxPlayers ||
			input.MatchBatch != "" && (!ValidKey(input.MatchBatch, 64) || input.Filter != nil || input.Personal != nil || mode.ConfirmMatchMember == nil) {
			return ErrInvalid
		}
		if len(input.Prepared) != 0 && (len(input.Members) != 1 || input.Members[0].Account != view.Owner || !view.Unlisted ||
			view.Personal || view.ParentRoom != "" || input.MatchBatch != "" || input.Filter != nil || input.Personal != nil || mode.PrepareAdmission == nil) {
			return ErrInvalid
		}
		if a.rooms.roomModeFingerprint(view.Mode) != input.ModeFingerprint {
			return netcode.ErrRoomLocked
		}
		members := make([]Character, 0, len(input.Members))
		for _, ref := range input.Members {
			member, err := a.store.Character(r.Context(), ref.Account, ref.Character)
			if err != nil {
				return err
			}
			member.roomAccess = ref.RoomAccess
			member.matchBatch = input.MatchBatch
			member.prepared = input.Prepared
			members = append(members, member)
		}
		grants, err := a.rooms.reservePersonal(r.Context(), view.ID, members, input.Filter, input.Personal)
		return Respond(w, grants, err)
	})
}

func (r *Rooms) allocate(ctx context.Context, owner string, request roomdirectory.CreateRoom, requestID string, match bool) (roomdirectory.RoomView, error) {
	return r.allocateRoom(ctx, owner, request, requestID, match, "", "", 0)
}

func (r *Rooms) allocateRoom(ctx context.Context, owner string, request roomdirectory.CreateRoom, requestID string, match bool,
	joinFilterKey, preferredRegion string, activitySeats int) (roomdirectory.RoomView, error) {
	d := r.directory
	if d == nil {
		return r.createRoom(ctx, owner, request, requestID, match, "", "", activityAllocation{seats: activitySeats})
	}
	if requestID == "" {
		requestID = rand.Text()
	}
	request.Name = strings.TrimSpace(request.Name)
	mode, found := r.modes[request.Mode]
	if !found || !validName(request.Name) || !mode.validLabels(request.Labels) || !ValidKey(requestID, 96) ||
		!mode.allowsActivitySeats(request, activitySeats) {
		return roomdirectory.RoomView{}, ErrInvalid
	}
	if mode.Parent != "" {
		return roomdirectory.RoomView{}, ErrForbidden
	}
	if prior, err := r.previousRoom(ctx, owner, requestID, request); !errors.Is(err, ErrNotFound) {
		return prior, err
	}
	if (mode.Persistent || request.Personal) && !match {
		if prior, err := r.activeWorld(ctx, owner, request); !errors.Is(err, ErrNotFound) {
			return prior, err
		}
	}
	if err := r.checkModeAdmission(ctx, request.Mode); err != nil {
		return roomdirectory.RoomView{}, err
	}
	placementStarted := time.Now()
	hosts, err := d.allocationHosts(ctx, HostPlacementRequest{Mode: request.Mode, PreferredRegion: preferredRegion})
	r.directoryMetrics.observePhase(hostPlacementQueryPhase, placementStarted, err)
	if err != nil {
		return roomdirectory.RoomView{}, err
	}
	if len(hosts) == 0 {
		return roomdirectory.RoomView{}, netcode.ErrRoomLocked
	}
	last := roomdirectory.ErrUnavailable
	for _, host := range hosts {
		if err := ctx.Err(); err != nil {
			return roomdirectory.RoomView{}, err
		}
		var room roomdirectory.RoomView
		var createErr error
		if host.ID == r.node.ID {
			room, createErr = r.createRoom(ctx, owner, request, requestID, match, "", joinFilterKey, activityAllocation{seats: activitySeats})
		} else {
			room, createErr = d.createOnHost(ctx, host,
				remoteRoomAllocation{Owner: owner, Request: request, RequestID: requestID, Match: match,
					JoinFilterKey: joinFilterKey, ActivitySeats: activitySeats, ModeFingerprint: d.modeFingerprints[request.Mode]})
		}
		if createErr == nil {
			return room, nil
		}
		if !errors.Is(createErr, roomdirectory.ErrUnavailable) && !errors.Is(createErr, netcode.ErrRoomBusy) && !errors.Is(createErr, netcode.ErrRoomLocked) {
			return roomdirectory.RoomView{}, createErr
		}
		last = createErr
		// A transport failure can follow a successful commit on the recipient.
		if prior, err := r.previousRoom(ctx, owner, requestID, request); !errors.Is(err, ErrNotFound) {
			return prior, err
		}
	}
	return roomdirectory.RoomView{}, last
}

func (d *roomDirectory) createOnHost(ctx context.Context, host roomdirectory.Node, input remoteRoomAllocation) (roomdirectory.RoomView, error) {
	if deadline, bounded := ctx.Deadline(); bounded {
		var cancel context.CancelFunc
		// Retain half the remaining caller budget for durable reconciliation,
		// another candidate, and (for matches) ticket issuance.
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	return hostCall[roomdirectory.RoomView](ctx, d, host, http.MethodPost, "/internal/v1/rooms", input)
}

func (r *Rooms) closeAllocated(ctx context.Context, room roomdirectory.RoomView) error {
	if room.Node.ID == r.node.ID {
		return r.forceClose(ctx, room.ID)
	}
	_, err := hostCall[struct{}](ctx, r.directory, room.Node, http.MethodDelete, "/internal/v1/rooms/"+room.ID, nil)
	return err
}

func (r *Rooms) reserveMatch(ctx context.Context, room roomdirectory.RoomView, characters []Character) ([]admission.Grant, error) {
	return r.reserveHosted(ctx, room, characters, nil)
}

func (d *roomDirectory) reserveJoinOnHost(ctx context.Context, host roomdirectory.Node, character Character, filter JoinRoomFilter) (admission.Grant, error) {
	grant, err := hostCall[admission.Grant](ctx, d, host, http.MethodPost, roomJoinCandidatePath, remoteJoinCandidate{
		Member:          admissionMember(character),
		Filter:          filter,
		ModeFingerprint: d.modeFingerprints[filter.Mode],
	})
	if err == nil && (grant.Character != character.ID || grant.Room.Node.ID != host.ID ||
		!ValidKey(grant.Room.ID, 64) || !filter.Matches(grant.Room) || grant.Ticket == "") {
		return admission.Grant{}, roomdirectory.ErrUnavailable
	}
	return grant, err
}

func (r *Rooms) reserveHosted(ctx context.Context, room roomdirectory.RoomView, characters []Character, filter *JoinRoomFilter) ([]admission.Grant, error) {
	return r.reserveHostedPersonal(ctx, room, characters, filter, nil)
}

func (r *Rooms) roomModeFingerprint(mode string) string {
	if parent := r.modes[mode].Parent; parent != "" {
		mode = parent
	}
	return r.directory.modeFingerprints[mode]
}

func (r *Rooms) reserveHostedPersonal(ctx context.Context, room roomdirectory.RoomView, characters []Character,
	filter *JoinRoomFilter, personal *personalReservation) ([]admission.Grant, error) {
	if room.Node.ID == r.node.ID {
		return r.reservePersonal(ctx, room.ID, characters, filter, personal)
	}
	d := r.directory
	if d == nil {
		return nil, roomdirectory.ErrUnavailable
	}
	members := make([]admission.Member, 0, len(characters))
	for _, character := range characters {
		members = append(members, admissionMember(character))
	}
	var matchBatch string
	var prepared json.RawMessage
	if len(characters) > 0 {
		matchBatch = characters[0].matchBatch
		prepared = characters[0].prepared
	}
	grants, err := hostCall[[]admission.Grant](ctx, d, room.Node, http.MethodPost, "/internal/v1/rooms/"+room.ID+"/reservations",
		remotePartyAdmission{Mode: room.Mode, ModeFingerprint: r.roomModeFingerprint(room.Mode), Members: members,
			MatchBatch: matchBatch, Prepared: prepared, Filter: filter, Personal: personal})
	if err != nil {
		return nil, err
	}
	if len(grants) != len(characters) {
		return nil, roomdirectory.ErrUnavailable
	}
	for i, grant := range grants {
		if grant.Character != characters[i].ID || grant.Room.ID != room.ID || grant.Room.Node.ID != room.Node.ID ||
			grant.Room.WorldID != room.WorldID {
			return nil, roomdirectory.ErrUnavailable
		}
	}
	return grants, nil
}

func hostCall[T any](ctx context.Context, directory *roomDirectory, node roomdirectory.Node, method, path string, input any) (T, error) {
	var output T
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return output, err
		}
		body = bytes.NewReader(encoded)
	}
	req, err := directory.request(ctx, node, method, path, body)
	if err != nil {
		return output, err
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := directory.client.Do(req)
	if err != nil {
		return output, errors.Join(roomdirectory.ErrUnavailable, err)
	}
	defer res.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(res.Body, 64<<10))
	switch res.StatusCode {
	case http.StatusOK:
		if err := decoder.Decode(&output); err != nil {
			return output, roomdirectory.ErrUnavailable
		}
		return output, nil
	case http.StatusNoContent:
		return output, nil
	default:
		var failure struct{ Code string }
		if err := decoder.Decode(&failure); err != nil {
			return output, roomdirectory.ErrUnavailable
		}
		if path == roomJoinCandidatePath && res.StatusCode == http.StatusConflict && failure.Code == incompatibleRoomCandidateCode {
			return output, errIncompatibleRoomCandidate
		}
		return output, roomRoutingError(failure.Code)
	}
}

func roomRoutingError(code string) error {
	switch code {
	case "invalid":
		return ErrInvalid
	case "unauthorized":
		return ErrUnauthorized
	case "not_found":
		return ErrNotFound
	case "forbidden":
		return ErrForbidden
	case "conflict":
		return ErrConflict
	case "world_recovering":
		return errPersonalWorldRecovering
	case "world_owner_offline":
		return admission.ErrWorldOwnerOffline
	case "world_visits_closed":
		return admission.ErrVisitsClosed
	case "room_full":
		return netcode.ErrRoomFull
	case "room_closed":
		return netcode.ErrRoomClosed
	case "mode_paused":
		return admission.ErrPaused
	case "room_locked":
		return netcode.ErrRoomLocked
	case "busy":
		return netcode.ErrRoomBusy
	default:
		return roomdirectory.ErrUnavailable
	}
}
