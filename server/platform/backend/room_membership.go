package backend

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const roomMembershipSetup = 4 * time.Second
const roomMembershipHeartbeat = 8 * time.Second

type roomRosterMember struct {
	Character string              `json:"character_id"`
	Actor     netcode.ActorID     `json:"actor_id"`
	State     netcode.MemberState `json:"state"`
	Hidden    bool                `json:"hidden,omitempty"`
}

func rosterMember(member netcode.RoomSeatMembership) roomRosterMember {
	return roomRosterMember{member.Principal, member.Actor, member.State, member.Hidden}
}

type roomRosterSnapshot struct {
	Room    string             `json:"room_id"`
	Epoch   string             `json:"epoch"`
	Self    roomRosterMember   `json:"self"`
	Members []roomRosterMember `json:"members"`
}

type roomRosterChanges struct {
	Self    *roomRosterMember  `json:"self,omitempty"`
	Joins   []roomRosterMember `json:"joins"`
	Updates []roomRosterMember `json:"updates"`
	Leaves  []roomRosterMember `json:"leaves"`
}

func roomRosterPeers(seats []netcode.RoomSeatMembership, self netcode.ActorID) []roomRosterMember {
	members := make([]roomRosterMember, 0, len(seats))
	for _, seat := range seats {
		if seat.Actor != self && !seat.Hidden {
			members = append(members, rosterMember(seat))
		}
	}
	return members
}

func roomRosterDelta(change netcode.RoomMembershipChanges, self netcode.ActorID) (roomRosterChanges, bool) {
	delta := roomRosterChanges{Joins: roomRosterPeers(change.Joins, self),
		Updates: roomRosterPeers(change.Updates, self), Leaves: roomRosterPeers(change.Leaves, self)}
	for _, seat := range change.Updates {
		if seat.Actor == self {
			member := rosterMember(seat)
			delta.Self = &member
			break
		}
	}
	return delta, delta.Self != nil || len(delta.Joins)+len(delta.Updates)+len(delta.Leaves) != 0
}

func roomRosterSelf(members []netcode.RoomSeatMembership, character string) (netcode.RoomSeatMembership, bool) {
	index := slices.IndexFunc(members, func(seat netcode.RoomSeatMembership) bool { return seat.Principal == character })
	if index < 0 {
		return netcode.RoomSeatMembership{}, false
	}
	return members[index], true
}

func (a *API) registerRoomMembershipRoute() {
	const pattern = "GET /v1/rooms/{room}/members/live"
	a.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if err := a.streamRoomMembership(w, r); err != nil {
			a.writeError(w, pattern, err)
		}
	})
}

func roomMembershipCharacter(r *http.Request) (string, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values) != 1 || len(values["character_id"]) != 1 || !ValidKey(values.Get("character_id"), 64) {
		return "", ErrInvalid
	}
	return values.Get("character_id"), nil
}

func (a *API) streamRoomMembership(w http.ResponseWriter, r *http.Request) error {
	setup, cancel := context.WithTimeout(r.Context(), roomMembershipSetup)
	defer cancel()
	user, err := a.authenticate(r.WithContext(setup), "game")
	if err != nil {
		return err
	}
	character, err := roomMembershipCharacter(r)
	id := r.PathValue("room")
	if err != nil || !ValidKey(id, netcode.MaxRoomNameBytes) {
		return ErrInvalid
	}
	watch, err := a.live.subscribe(user.ID, liveSubscription{})
	if err != nil {
		return err
	}
	defer a.live.unsubscribe(watch)
	room, found := a.rooms.localRoom(id)
	if !found {
		directory := a.rooms.directory
		if directory == nil || directory.authenticated(r) {
			return ErrNotFound
		}
		view, err := a.rooms.lookup(setup, id)
		if err != nil {
			return err
		}
		if view.Node.ID == a.rooms.node.ID {
			return ErrNotFound
		}
		return a.forwardRoomMembership(setup, w, r, view.Node)
	}
	if !a.rooms.LeaseActive() {
		return roomdirectory.ErrUnavailable
	}
	initial, self, err := a.rooms.authorizeRoomMembership(room, user, character)
	if err != nil {
		return err
	}
	if err := setup.Err(); err != nil {
		return err
	}
	cancel()
	return a.writeRoomMembership(w, r, room, user, initial, self)
}

func (r *Rooms) authorizeRoomMembership(room *netcode.Room, user Identity, character string) (netcode.RoomMembershipView, netcode.RoomSeatMembership, error) {
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	placed := r.placements[character]
	if room.Closed() {
		return netcode.RoomMembershipView{}, netcode.RoomSeatMembership{}, ErrNotFound
	}
	if placed.room != room || placed.account != user.ID || (placed.access.Session != "" && placed.access.Session != user.SessionID) {
		return netcode.RoomMembershipView{}, netcode.RoomSeatMembership{}, ErrForbidden
	}
	view := room.Membership(0)
	self, found := roomRosterSelf(view.Members, character)
	if !found {
		return netcode.RoomMembershipView{}, netcode.RoomSeatMembership{}, ErrForbidden
	}
	return view, self, nil
}

func membershipStreamHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
}

func (a *API) writeRoomMembership(w http.ResponseWriter, r *http.Request, room *netcode.Room, user Identity,
	view netcode.RoomMembershipView, self netcode.RoomSeatMembership,
) error {
	membershipStreamHeaders(w)
	writer := http.NewResponseController(w)
	write := func(event string, payload any) bool {
		data, err := json.Marshal(payload)
		return err == nil && writeLiveJSON(w, writer, event, data)
	}
	snapshot := func(view netcode.RoomMembershipView, self netcode.RoomSeatMembership) bool {
		return write("snapshot", roomRosterSnapshot{Room: room.Name(), Epoch: strconv.FormatUint(room.Epoch(), 10),
			Self: rosterMember(self), Members: roomRosterPeers(view.Members, self.Actor)})
	}
	revoke := func(reason string) {
		_ = write("revoked", struct {
			Reason string `json:"reason"`
		}{reason})
	}
	reason := RealtimeTransportError
	closed := func() bool {
		if !a.rooms.LeaseActive() {
			revoke("authority_lost")
			reason = RealtimeEndReason(netcode.SeatAuthorityLost)
			return true
		}
		if room.Closed() {
			revoke("room_closed")
			reason = RealtimeEndReason(netcode.SeatRoomClosed)
			return true
		}
		return false
	}
	if room.Closed() || !a.rooms.LeaseActive() {
		return netcode.ErrRoomClosed
	}
	if !snapshot(view, self) {
		return nil
	}
	r, end := a.beginRealtimeHTTP(w, writer, r, user, RealtimeSessionEvent{Transport: RealtimeRoomMembersSSE,
		Room: room.Name(), Epoch: room.Epoch(), Actor: self.Actor, Principal: self.Principal})
	defer func() { end(reason) }()
	ping := time.NewTicker(roomMembershipHeartbeat)
	defer ping.Stop()
	for {
		var heartbeat bool
		select {
		case <-r.Context().Done():
			reason = RealtimeDisconnected
			return nil
		case <-a.live.done:
			reason = RealtimeHostShutdown
			return nil
		case <-room.Done():
			closed()
			return nil
		case <-ping.C:
			heartbeat = true
		case <-view.Changed:
		}
		if closed() {
			return nil
		}
		view = room.Membership(view.Revision)
		current, found := roomRosterSelf(view.Members, self.Principal)
		if !found || current.Actor != self.Actor {
			revoke("left")
			reason = RealtimeEndReason(netcode.SeatExplicitLeave)
			return nil
		}
		var changes []roomRosterChanges
		for _, change := range view.Changes {
			if delta, visible := roomRosterDelta(change, self.Actor); visible {
				changes = append(changes, delta)
			}
		}
		if !heartbeat && !view.Reset && len(changes) == 0 {
			continue
		}
		check, cancel := context.WithTimeout(r.Context(), roomMembershipSetup)
		currentUser, err := a.authenticate(r.WithContext(check), "game")
		cancel()
		if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrForbidden) || err == nil &&
			(currentUser.SessionID != user.SessionID || currentUser.ID != user.ID) {
			revoke("session_revoked")
			reason = RealtimeAuthorizationLost
			return nil
		}
		if err != nil {
			reason = realtimeFailureReason(err)
			return nil
		}
		if closed() {
			return nil
		}
		if view.Reset && !snapshot(view, current) {
			return nil
		}
		for _, change := range changes {
			if !write("members", change) {
				return nil
			}
		}
		if heartbeat && !view.Reset && len(changes) == 0 && !writeLive(w, writer, nil) {
			return nil
		}
	}
}

func (a *API) forwardRoomMembership(setup context.Context, w http.ResponseWriter, r *http.Request, node roomdirectory.Node) error {
	directory := a.rooms.directory
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		select {
		case <-a.live.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	req, err := directory.request(ctx, node, http.MethodGet, r.URL.RequestURI(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	req.Header.Set("Accept", "text/event-stream")
	// Bound the handshake without putting a four-second deadline on the
	// lifetime of the streaming response.
	stopSetup := context.AfterFunc(setup, cancel)
	client := &http.Client{Transport: directory.client.Transport, CheckRedirect: directory.client.CheckRedirect}
	response, err := client.Do(req)
	stopSetup()
	if err != nil {
		return roomdirectory.ErrUnavailable
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if response.StatusCode < 400 {
			return roomdirectory.ErrUnavailable
		}
		w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(response.Body, 4<<10))
		return nil
	}
	if response.Header.Get("Content-Type") != "text/event-stream" {
		return roomdirectory.ErrUnavailable
	}
	membershipStreamHeaders(w)
	target := roomMembershipProxy{w: w, writer: http.NewResponseController(w)}
	_, _ = io.CopyBuffer(target, response.Body, make([]byte, 4<<10))
	return nil
}

type roomMembershipProxy struct {
	w      http.ResponseWriter
	writer *http.ResponseController
}

func (p roomMembershipProxy) Write(data []byte) (int, error) {
	if err := p.writer.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return 0, err
	}
	count, err := p.w.Write(data)
	if err == nil {
		err = p.writer.Flush()
	}
	if err == nil {
		err = p.writer.SetWriteDeadline(time.Time{})
	}
	return count, err
}
