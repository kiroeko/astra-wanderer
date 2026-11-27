package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sync"
	"time"

	netcode "github.com/kiroeko/astra-wanderer/server"
)

type MatchRequest struct {
	Mode        string `json:"mode"`
	PartyID     string `json:"party_id"`
	CharacterID string `json:"character_id"`
	RoomID      string `json:"room_id"`
}

type MatchStatus struct {
	ID        string     `json:"id"`
	Mode      string     `json:"mode"`
	State     string     `json:"state"`
	Players   int        `json:"players"`
	ExpiresAt time.Time  `json:"expires_at"`
	Grant     *JoinGrant `json:"grant,omitempty"`
}

type matchTicket struct {
	matchID    string
	request    MatchRequest
	leader     string
	characters []Character
	expires    time.Time
	grants     []JoinGrant
	left       []bool
	failure    string
}

type Matchmaker struct {
	rooms *Rooms
	mu    sync.Mutex
	queue []*matchTicket
}

func (m *Matchmaker) submit(ctx context.Context, user Identity, request MatchRequest, store *Store) (MatchStatus, error) {
	mode, exists := m.rooms.modes[request.Mode]
	if !exists || request.PartyID != "" && request.CharacterID != "" {
		return MatchStatus{}, ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(time.Now())
	if ticket, index, err := m.activeTicket(ctx, user.ID); err != nil {
		return MatchStatus{}, err
	} else if ticket != nil {
		if ticket.request == request && ticket.leader == user.ID {
			return ticket.status(index), nil
		}
		return MatchStatus{}, ErrConflict
	}
	if m.rooms.Draining() {
		return MatchStatus{}, netcode.ErrRoomLocked
	}
	if len(m.queue) >= 1024 {
		return MatchStatus{}, netcode.ErrRoomBusy
	}
	characters, err := matchCharacters(ctx, store, user, request, mode.Options.Config.MaxPlayers)
	if err != nil {
		return MatchStatus{}, err
	}
	for _, character := range characters {
		if prior, _, err := m.activeTicket(ctx, character.AccountID); err != nil {
			return MatchStatus{}, err
		} else if prior != nil {
			return MatchStatus{}, ErrConflict
		}
	}
	ticket := &matchTicket{
		matchID: rand.Text(), request: request, leader: user.ID, characters: characters,
		expires: time.Now().UTC().Add(3 * time.Minute),
	}
	if request.RoomID != "" {
		room, err := m.rooms.lookup(ctx, request.RoomID)
		if err != nil {
			return MatchStatus{}, err
		}
		if room.Mode != request.Mode {
			return MatchStatus{}, ErrInvalid
		}
		grants, err := m.rooms.reserveMatch(ctx, room, characters)
		if err != nil {
			return MatchStatus{}, err
		}
		ticket.resolve(grants)
	}
	m.queue = append(m.queue, ticket)
	if request.RoomID == "" {
		m.match(ctx, request.Mode, mode.Options.Config.MaxPlayers)
	}
	_, index := m.byAccount(user.ID)
	return ticket.status(index), nil
}

func matchCharacters(ctx context.Context, store *Store, user Identity, request MatchRequest, capacity int) ([]Character, error) {
	if request.PartyID == "" {
		character, err := store.Character(ctx, user.ID, request.CharacterID)
		if err != nil {
			return nil, err
		}
		return []Character{character}, nil
	}
	party, err := store.PartyFor(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	if party == nil || party.ID != request.PartyID || party.LeaderID != user.ID {
		return nil, ErrForbidden
	}
	if len(party.Members) > capacity {
		return nil, netcode.ErrRoomFull
	}
	characters := make([]Character, 0, len(party.Members))
	for _, member := range party.Members {
		if !member.Ready || member.CharacterID == "" || !member.Online {
			return nil, ErrConflict
		}
		character, err := store.Character(ctx, member.AccountID, member.CharacterID)
		if err != nil {
			return nil, err
		}
		characters = append(characters, character)
	}
	return characters, nil
}

func (m *Matchmaker) Tick(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(time.Now())
	if m.rooms.Draining() {
		return
	}
	for _, mode := range m.rooms.Modes() {
		m.match(ctx, mode.Key, mode.Capacity)
	}
}

func (m *Matchmaker) match(ctx context.Context, mode string, capacity int) {
	var selected []*matchTicket
	var characters []Character
	for _, ticket := range m.queue {
		if ticket.grants != nil || ticket.failure != "" || ticket.request.Mode != mode || len(characters)+len(ticket.characters) > capacity {
			continue
		}
		selected = append(selected, ticket)
		characters = append(characters, ticket.characters...)
		if len(characters) == capacity {
			break
		}
	}
	if len(characters) != capacity {
		return
	}
	room, err := m.rooms.allocate(ctx, selected[0].leader, CreateRoom{Name: "匹配房间", Mode: mode, Unlisted: true}, "match-"+selected[0].matchID, true)
	if err != nil {
		return
	}
	grants, err := m.rooms.reserveMatch(ctx, room, characters)
	if err != nil {
		m.rooms.closeAllocated(ctx, room)
		// Invalid member placement requires a fresh request, while pressure may clear.
		if errors.Is(err, ErrConflict) || errors.Is(err, netcode.ErrIdentityInUse) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrForbidden) {
			for _, ticket := range selected {
				ticket.failure = "placement_conflict"
			}
		}
		return
	}
	for _, ticket := range selected {
		count := len(ticket.characters)
		ticket.resolve(grants[:count])
		grants = grants[count:]
	}
}

func (m *Matchmaker) Current(ctx context.Context, account string) (MatchStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(time.Now())
	if ticket, index, err := m.activeTicket(ctx, account); err != nil {
		return MatchStatus{}, err
	} else if ticket != nil {
		return ticket.status(index), nil
	}
	return MatchStatus{State: "idle"}, nil
}

func (m *Matchmaker) Cancel(ctx context.Context, account string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(time.Now())
	ticket, _, err := m.activeTicket(ctx, account)
	if err != nil {
		return err
	}
	if ticket == nil {
		return nil
	}
	if ticket.grants != nil {
		return ErrConflict
	}
	m.queue = slices.DeleteFunc(m.queue, func(item *matchTicket) bool { return ticket == item })
	return nil
}

func (m *Matchmaker) activeTicket(ctx context.Context, account string) (*matchTicket, int, error) {
	ticket, index := m.byAccount(account)
	if ticket == nil || ticket.grants == nil {
		return ticket, index, nil
	}
	grant := ticket.grants[index]
	if grant.Room.Node.ID != m.rooms.node.ID {
		held, err := m.rooms.directory.hasSeat(ctx, grant.Room.ID, grant.Character)
		if err != nil {
			return nil, -1, err
		}
		if !held {
			ticket.left[index] = true
			return nil, -1, nil
		}
	}
	return ticket, index, nil
}

func (m *Matchmaker) byAccount(account string) (*matchTicket, int) {
	for _, ticket := range m.queue {
		for index, character := range ticket.characters {
			if character.AccountID == account && (ticket.left == nil || !ticket.left[index]) {
				return ticket, index
			}
		}
	}
	return nil, -1
}

func (m *Matchmaker) expire(now time.Time) {
	m.queue = slices.DeleteFunc(m.queue, func(ticket *matchTicket) bool {
		if !now.Before(ticket.expires) {
			return true
		}
		if ticket.grants == nil {
			return false
		}
		room := ticket.grants[0].Room
		if room.Node.ID == m.rooms.node.ID {
			if _, err := m.rooms.Get(room.ID); err != nil {
				return true
			}
		}
		return !slices.Contains(ticket.left, false)
	})
}

func (m *Matchmaker) roomLeft(account, room string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ticket, index := m.byAccount(account); ticket != nil && ticket.grants != nil && ticket.grants[index].Room.ID == room {
		ticket.left[index] = true
	}
}

// A party edit invalidates queued membership. A confirmed match already
// belongs to individual reserved players and is released through the room API.
func (m *Matchmaker) editParty(partyID string, edit func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := edit(); err != nil {
		return err
	}
	m.queue = slices.DeleteFunc(m.queue, func(ticket *matchTicket) bool {
		return ticket.request.PartyID == partyID && ticket.grants == nil
	})
	return nil
}

func (t *matchTicket) resolve(grants []JoinGrant) {
	t.grants = grants
	t.left = make([]bool, len(grants))
	for _, grant := range grants {
		if grant.ExpiresAt.Before(t.expires) {
			t.expires = grant.ExpiresAt
		}
	}
}

func (t *matchTicket) status(index int) MatchStatus {
	status := MatchStatus{ID: t.matchID, Mode: t.request.Mode, State: "queued", Players: len(t.characters), ExpiresAt: t.expires}
	if t.failure != "" {
		status.State = "failed"
	}
	if t.grants != nil && index >= 0 {
		grant := t.grants[index]
		status.State, status.Grant = "matched", &grant
	}
	return status
}
