package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	netcode "github.com/kiroeko/astra-wanderer/server"
)

const (
	reservationTTL     = 20 * time.Second
	maxRoomsPerAccount = 4
)

type Node struct {
	ID       string `json:"id"`
	API      string `json:"api"`
	UDP      string `json:"udp"`
	DirectIP bool   `json:"direct_ip"`
}

type Mode struct {
	Key           string
	Options       netcode.RoomOptions
	AdmissionData func(Character) ([]byte, error)
}

type ModeView struct {
	Key      string `json:"key"`
	Capacity int    `json:"capacity"`
}

type CreateRoom struct {
	Name     string `json:"name"`
	Mode     string `json:"mode"`
	Unlisted bool   `json:"unlisted"`
}

type RoomView struct {
	ID string `json:"id"`
	CreateRoom
	Owner        string `json:"owner"`
	Node         Node   `json:"node"`
	Capacity     int    `json:"capacity"`
	Connected    int    `json:"connected"`
	Reconnecting int    `json:"reconnecting"`
	Reserved     int    `json:"reserved"`
	Accepting    bool   `json:"accepting"`
}

type JoinGrant struct {
	Room      RoomView  `json:"room"`
	Character string    `json:"character_id"`
	Ticket    string    `json:"ticket"`
	ExpiresAt time.Time `json:"expires_at"`
}

type roomInstance struct {
	room       *netcode.Room
	definition CreateRoom
	owner      string
	requestID  string
	matchRoom  bool
	idleSince  time.Time
}

type placement struct {
	room    *netcode.Room
	account string
}

type Rooms struct {
	network *netcode.Server
	node    Node
	modes   map[string]Mode

	mu       sync.RWMutex
	items    map[string]roomInstance
	draining bool

	// A character can have one reservation or live seat across local rooms.
	// This lock never enters the network loop or holds a database connection.
	admitMu    sync.Mutex
	placements map[string]placement
	bans       map[string]time.Time
}

func NewRooms(network *netcode.Server, node Node, modes []Mode) (*Rooms, error) {
	if network == nil || !validKey(node.ID, 64) || !validOrigin(node.API) || node.UDP == "" || len(modes) == 0 {
		return nil, ErrInvalid
	}
	rooms := &Rooms{
		network: network, node: node, modes: make(map[string]Mode, len(modes)),
		items: make(map[string]roomInstance), placements: make(map[string]placement), bans: make(map[string]time.Time),
	}
	for _, mode := range modes {
		if _, duplicate := rooms.modes[mode.Key]; duplicate || !validKey(mode.Key, 64) || mode.Options.NewWorld == nil {
			return nil, ErrInvalid
		}
		rooms.modes[mode.Key] = mode
	}
	return rooms, nil
}

func (r *Rooms) Modes() []ModeView {
	result := make([]ModeView, 0, len(r.modes))
	for _, key := range slices.Sorted(maps.Keys(r.modes)) {
		result = append(result, ModeView{Key: key, Capacity: r.modes[key].Options.Config.MaxPlayers})
	}
	return result
}

func (r *Rooms) Create(owner string, request CreateRoom, requestID string) (RoomView, error) {
	return r.create(owner, request, requestID, false)
}

func (r *Rooms) create(owner string, request CreateRoom, requestID string, matchRoom bool) (RoomView, error) {
	request.Name = strings.TrimSpace(request.Name)
	mode, exists := r.modes[request.Mode]
	if !exists || !validName(request.Name) || requestID != "" && !validKey(requestID, 96) {
		return RoomView{}, ErrInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.draining {
		return RoomView{}, netcode.ErrRoomLocked
	}
	count := 0
	for id, item := range r.items {
		if item.room.Closed() {
			r.network.RemoveRoom(id)
			delete(r.items, id)
			continue
		}
		if item.owner == owner {
			count++
			if requestID != "" && requestID == item.requestID {
				if request != item.definition {
					return RoomView{}, ErrConflict
				}
				return r.view(item), nil
			}
		}
	}
	if count >= maxRoomsPerAccount {
		return RoomView{}, netcode.ErrRoomBusy
	}
	room, err := r.network.AddRoom(rand.Text(), mode.Options)
	if err != nil {
		return RoomView{}, err
	}
	item := roomInstance{room: room, definition: request, owner: owner, requestID: requestID,
		matchRoom: matchRoom, idleSince: time.Now()}
	r.items[room.Name()] = item
	return r.view(item), nil
}

func (r *Rooms) List(viewer, mode string, all bool) []RoomView {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]RoomView, 0, len(r.items))
	for _, key := range slices.Sorted(maps.Keys(r.items)) {
		item := r.items[key]
		if !all && (item.room.Closed() || item.definition.Unlisted && item.owner != viewer) ||
			mode != "" && item.definition.Mode != mode {
			continue
		}
		result = append(result, r.view(item))
	}
	return result
}

func (r *Rooms) Get(id string) (RoomView, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	item, found := r.items[id]
	if !found || item.room.Closed() {
		return RoomView{}, ErrNotFound
	}
	return r.view(item), nil
}

func (r *Rooms) Draining() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.draining
}

func (r *Rooms) view(item roomInstance) RoomView {
	occupancy := item.room.Occupancy()
	return RoomView{
		ID: item.room.Name(), CreateRoom: item.definition, Owner: item.owner, Node: r.node,
		Capacity: occupancy.Capacity, Connected: occupancy.Connected, Reserved: occupancy.Reserved,
		Reconnecting: occupancy.Reconnecting, Accepting: occupancy.Accepting && !r.draining,
	}
}

func (r *Rooms) Reserve(ctx context.Context, roomID string, characters []Character) ([]JoinGrant, error) {
	r.mu.RLock()
	item, found := r.items[roomID]
	draining := r.draining
	r.mu.RUnlock()
	if !found {
		return nil, ErrNotFound
	}
	if draining {
		return nil, netcode.ErrRoomLocked
	}
	mode := r.modes[item.definition.Mode]
	admissions := make([]netcode.Admission, len(characters))
	for index, character := range characters {
		actorData, err := mode.actorData(character)
		if err != nil {
			return nil, err
		}
		admissions[index] = netcode.Admission{Principal: character.ID, ActorData: actorData}
	}
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	for _, character := range characters {
		if time.Now().Before(r.bans[character.AccountID]) {
			return nil, ErrForbidden
		}
		if other := r.placements[character.ID].room; other != nil && other != item.room {
			if slices.ContainsFunc(other.Members(), func(m netcode.RoomMember) bool { return m.Principal == character.ID }) {
				return nil, ErrConflict
			}
			delete(r.placements, character.ID)
		}
	}
	reserved, err := item.room.ReserveSeats(ctx, admissions, reservationTTL)
	if err != nil {
		return nil, err
	}
	r.mu.RLock()
	view := r.view(item)
	r.mu.RUnlock()
	grants := make([]JoinGrant, len(reserved))
	for index, seat := range reserved {
		id := characters[index].ID
		r.placements[id] = placement{room: item.room, account: characters[index].AccountID}
		grants[index] = JoinGrant{
			Room: view, Character: id, Ticket: base64.RawURLEncoding.EncodeToString(seat.Ticket[:]), ExpiresAt: seat.ExpiresAt,
		}
	}
	return grants, nil
}

func (m Mode) actorData(character Character) ([]byte, error) {
	if m.AdmissionData != nil {
		return m.AdmissionData(character)
	}
	var data bytes.Buffer
	if err := json.Compact(&data, character.Save.Data); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}

func (r *Rooms) Leave(ctx context.Context, roomID, characterID string) error {
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	r.mu.RLock()
	item, found := r.items[roomID]
	r.mu.RUnlock()
	if !found {
		return ErrNotFound
	}
	if err := item.room.Leave(ctx, characterID); err != nil {
		return err
	}
	if r.placements[characterID].room == item.room {
		delete(r.placements, characterID)
	}
	return nil
}

func (r *Rooms) EnforceBan(ctx context.Context, account string, until time.Time) error {
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	if until.IsZero() {
		delete(r.bans, account)
		return nil
	}
	r.bans[account] = until
	var failures []error
	for id, placement := range r.placements {
		if placement.account != account {
			continue
		}
		if err := placement.room.Leave(ctx, id); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
			failures = append(failures, err)
			continue
		}
		delete(r.placements, id)
	}
	return errors.Join(failures...)
}

func (r *Rooms) Close(roomID, requester string, manage bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, found := r.items[roomID]
	if !found {
		return ErrNotFound
	}
	if !manage && requester != item.owner {
		return ErrForbidden
	}
	err := r.network.RemoveRoom(roomID)
	if item.room.Closed() {
		delete(r.items, roomID)
	}
	return err
}

func (r *Rooms) Drain(ctx context.Context) error {
	r.mu.Lock()
	r.draining = true
	rooms := slices.Collect(maps.Values(r.items))
	r.mu.Unlock()
	var errorsFound []error
	for _, item := range rooms {
		if err := item.room.SetAccepting(ctx, false); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
			errorsFound = append(errorsFound, err)
		}
	}
	return errors.Join(errorsFound...)
}

// Reap releases placement records once neither the seat nor a reconnect hold
// exists. The runtime room is the source of truth for reservation expiry.
func (r *Rooms) Reap() {
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	members := make(map[*netcode.Room][]netcode.RoomMember)
	for id, placement := range r.placements {
		room := placement.room
		list, read := members[room]
		if !read {
			list = room.Members()
			members[room] = list
		}
		if !slices.ContainsFunc(list, func(member netcode.RoomMember) bool { return member.Principal == id }) {
			delete(r.placements, id)
		}
	}
	for id, until := range r.bans {
		if !time.Now().Before(until) {
			delete(r.bans, id)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for id, item := range r.items {
		if !item.matchRoom {
			continue
		}
		occupancy := item.room.Occupancy()
		if occupancy.Connected+occupancy.Reconnecting+occupancy.Reserved > 0 {
			item.idleSince = now
			r.items[id] = item
		} else if now.Sub(item.idleSince) >= time.Minute {
			r.network.RemoveRoom(id)
			delete(r.items, id)
		}
	}
}
