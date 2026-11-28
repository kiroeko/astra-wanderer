package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/netcode"
)

type MatchRequest struct {
	Mode              string                  `json:"mode"`
	PartyID           string                  `json:"party_id"`
	CharacterID       string                  `json:"character_id"`
	RoomID            string                  `json:"room_id"`
	Region            string                  `json:"region,omitempty"`
	MinPlayers        int                     `json:"min_players,omitempty"`
	MaxLevelGap       int                     `json:"max_level_gap,omitempty"`
	Labels            map[string]string       `json:"labels,omitempty"`
	NumericProperties NumericProperties       `json:"numeric_properties,omitempty"`
	NumericFilters    map[string]NumericRange `json:"numeric_filters,omitempty"`
}

type NumericRange struct {
	Min *float64 `json:"min,omitempty"`
	Max *float64 `json:"max,omitempty"`
}

// JSON null names a missing measurement and must not become numeric zero.
type NumericProperties map[string]float64

func (p *NumericProperties) UnmarshalJSON(data []byte) error {
	var values map[string]*float64
	if err := json.Unmarshal(data, &values); err != nil {
		return err
	}
	if values == nil {
		*p = nil
		return nil
	}
	result := make(NumericProperties, len(values))
	for name, value := range values {
		if value == nil || !finite(*value) {
			return ErrInvalid
		}
		result[name] = *value
	}
	*p = result
	return nil
}

func finite(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }

func (r NumericRange) valid() bool {
	return (r.Min != nil || r.Max != nil) && (r.Min == nil || finite(*r.Min)) &&
		(r.Max == nil || finite(*r.Max)) && (r.Min == nil || r.Max == nil || *r.Min <= *r.Max)
}

func sameBound(a, b *float64) bool { return a == b || a != nil && b != nil && *a == *b }

func validMatchNumbers(mode Mode, request MatchRequest) bool {
	if request.RoomID != "" && (len(request.NumericProperties) > 0 || len(request.NumericFilters) > 0) {
		return false
	}
	for key, value := range request.NumericProperties {
		if !slices.Contains(mode.NumericProperties, key) || !finite(value) {
			return false
		}
	}
	for key, bounds := range request.NumericFilters {
		if !slices.Contains(mode.NumericProperties, key) || !bounds.valid() {
			return false
		}
	}
	return true
}

func acceptsNumbers(filters map[string]NumericRange, properties map[string]float64) bool {
	for key, bounds := range filters {
		value, ok := properties[key]
		if !ok || bounds.Min != nil && value < *bounds.Min || bounds.Max != nil && value > *bounds.Max {
			return false
		}
	}
	return true
}

func compatibleNumbers(group []*matchTicket, other MatchRequest) bool {
	for _, ticket := range group {
		member := ticket.Data.Request
		if !acceptsNumbers(member.NumericFilters, other.NumericProperties) || !acceptsNumbers(other.NumericFilters, member.NumericProperties) {
			return false
		}
	}
	return true
}

func sameMatchRequest(a, b MatchRequest) bool {
	return a.Mode == b.Mode && a.PartyID == b.PartyID && a.CharacterID == b.CharacterID && a.RoomID == b.RoomID &&
		a.Region == b.Region && a.MinPlayers == b.MinPlayers && a.MaxLevelGap == b.MaxLevelGap && maps.Equal(a.Labels, b.Labels) &&
		maps.Equal(a.NumericProperties, b.NumericProperties) && maps.EqualFunc(a.NumericFilters, b.NumericFilters, func(left, right NumericRange) bool {
		return sameBound(left.Min, right.Min) && sameBound(left.Max, right.Max)
	})
}

type MatchStatus struct {
	ID        string     `json:"id"`
	Mode      string     `json:"mode"`
	State     string     `json:"state"`
	Players   int        `json:"players"`
	ExpiresAt time.Time  `json:"expires_at"`
	Grant     *JoinGrant `json:"grant,omitempty"`
}

type matchData struct {
	FormatVersion uint32         `json:"format_version"`
	Leader        string         `json:"leader"`
	Request       MatchRequest   `json:"request"`
	Members       []admissionRef `json:"members"`
	Grants        []JoinGrant    `json:"grants,omitempty"`
	LowLevel      int            `json:"low_level"`
	HighLevel     int            `json:"high_level"`
}

type matchTicket struct {
	ID, State, Batch string
	Created, Expires time.Time
	Data             matchData
}

func (t *matchTicket) status(slot int) MatchStatus {
	status := MatchStatus{ID: t.ID, Mode: t.Data.Request.Mode, State: t.State, Players: len(t.Data.Members), ExpiresAt: t.Expires}
	if t.State == "allocating" {
		status.State = "queued"
	} else if t.State == "matched" && slot >= 0 && slot < len(t.Data.Grants) {
		status.Grant = &t.Data.Grants[slot]
	}
	return status
}

type Matchmaker struct {
	rooms *Rooms
	store *Store
}

func (m *Matchmaker) submit(ctx context.Context, user Identity, request MatchRequest) (MatchStatus, error) {
	mode, exists := m.rooms.modes[request.Mode]
	capacity := mode.Options.Config.MaxPlayers
	if !exists || !mode.validLabels(request.Labels) || !validMatchNumbers(mode, request) || request.PartyID != "" && request.CharacterID != "" ||
		request.MinPlayers < 0 || request.MinPlayers > capacity || request.MaxLevelGap < 0 || request.MaxLevelGap > 10_000 ||
		request.Region != "" && !validKey(request.Region, 24) {
		return MatchStatus{}, ErrInvalid
	}
	if mode.Layout != nil && mode.Layout.Parent != "" || mode.Persistent && request.RoomID == "" {
		return MatchStatus{}, ErrForbidden
	}
	if request.MinPlayers == 0 {
		request.MinPlayers = capacity
	}
	var result MatchStatus
	err := m.coordinate(ctx, 1, func() error {
		if err := m.prune(ctx); err != nil {
			return err
		}
		existing, slot, err := m.activeTicket(ctx, user.ID, true)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.Data.Leader != user.ID || !sameMatchRequest(existing.Data.Request, request) {
				return ErrConflict
			}
			result = existing.status(slot)
			return nil
		}
		if m.rooms.directory == nil && m.rooms.Draining() {
			return netcode.ErrRoomLocked
		}
		count, err := m.count(ctx)
		if err != nil {
			return err
		}
		settings, err := m.store.runtimeSettings(ctx)
		if err != nil {
			return err
		}
		if count >= settings[matchQueueLimit].Value {
			return netcode.ErrRoomBusy
		}
		characters, err := matchCharacters(ctx, m.store, user.ID, request, capacity)
		if err != nil {
			return err
		}
		data := matchData{FormatVersion: 1, Leader: user.ID, Request: request, LowLevel: 10_000}
		for _, character := range characters {
			if old, _, err := m.activeTicket(ctx, character.AccountID, true); err != nil {
				return err
			} else if old != nil {
				return ErrConflict
			}
			level := characterLevel(character)
			data.Members = append(data.Members, admissionRef{Account: character.AccountID, Character: character.ID})
			data.LowLevel, data.HighLevel = min(data.LowLevel, level), max(data.HighLevel, level)
		}
		if request.MaxLevelGap != 0 && data.HighLevel-data.LowLevel > request.MaxLevelGap {
			return ErrConflict
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		lifetime := time.Duration(settings[matchTicketSeconds].Value) * time.Second
		ticket := &matchTicket{ID: rand.Text(), State: "queued", Created: now, Expires: now.Add(lifetime), Data: data}
		if request.RoomID != "" {
			room, err := m.rooms.lookup(ctx, request.RoomID)
			if err != nil {
				return err
			}
			if room.Mode != request.Mode || !matchesLabels(room.Labels, request.Labels) {
				return ErrInvalid
			}
			ticket.State, ticket.Batch = "allocating", ticket.ID
		}
		if err := m.insert(ctx, ticket); err != nil {
			return err
		}
		if request.RoomID != "" {
			if err := m.assign(ctx, []*matchTicket{ticket}, capacity); err != nil {
				return err
			}
		} else if err := m.fill(ctx, request.Mode, capacity, now); err != nil {
			return err
		}
		result, err = m.Current(ctx, user.ID)
		return err
	})
	return result, err
}

func characterLevel(character Character) int {
	var stats struct {
		Level int `json:"level"`
	}
	if err := json.Unmarshal(character.Save.Data, &stats); err != nil {
		return 1
	}
	return min(max(1, stats.Level), 10_000)
}

func matchCharacters(ctx context.Context, store *Store, leader string, request MatchRequest, capacity int) ([]Character, error) {
	if request.PartyID == "" {
		character, err := store.Character(ctx, leader, request.CharacterID)
		if err != nil {
			return nil, err
		}
		return []Character{character}, nil
	}
	party, err := store.PartyFor(ctx, leader)
	if err != nil {
		return nil, err
	}
	if party == nil || party.ID != request.PartyID || party.LeaderID != leader {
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

func (m *Matchmaker) Tick(ctx context.Context) error {
	if m.rooms.directory == nil && m.rooms.Draining() {
		return nil
	}
	return m.coordinate(ctx, 0, func() error {
		if err := m.prune(ctx); err != nil {
			return err
		}
		var delayed error
		for _, mode := range m.rooms.Modes() {
			delayed = errors.Join(delayed, m.resumeBatch(ctx, mode))
			delayed = errors.Join(delayed, m.fill(ctx, mode.Key, mode.Capacity, time.Now().UTC()))
		}
		return delayed
	})
}

func (m *Matchmaker) resumeBatch(ctx context.Context, mode ModeView) error {
	var batch string
	err := m.store.db.QueryRowContext(ctx, `SELECT batch_id FROM match_tickets WHERE match_state = 'allocating'
		AND mode_key = ? AND retry_at <= UTC_TIMESTAMP(6) ORDER BY retry_at, created_at, id LIMIT 1`, mode.Key).Scan(&batch)
	if isMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	tickets, err := m.candidates(ctx, mode.Key, batch)
	if err != nil || len(tickets) == 0 {
		return err
	}
	return m.assign(ctx, tickets, mode.Capacity)
}

func (m *Matchmaker) fill(ctx context.Context, mode string, capacity int, now time.Time) error {
	tickets, err := m.candidates(ctx, mode, "")
	if err != nil {
		return err
	}
	chosen := chooseMatch(tickets, capacity, now)
	if len(chosen) == 0 {
		return nil
	}
	if err := m.beginBatch(ctx, chosen); err != nil {
		return err
	}
	return m.assign(ctx, chosen, capacity)
}

func chooseMatch(tickets []*matchTicket, capacity int, now time.Time) []*matchTicket {
	const fillWait = 8 * time.Second
	for first, anchor := range tickets {
		count := len(anchor.Data.Members)
		chosen := []*matchTicket{anchor}
		low, high := anchor.Data.LowLevel, anchor.Data.HighLevel
		gap, minimum := anchor.Data.Request.MaxLevelGap, anchor.Data.Request.MinPlayers
		for _, candidate := range tickets[first+1:] {
			if count == capacity {
				break
			}
			data := candidate.Data
			if data.Request.Region != anchor.Data.Request.Region || !maps.Equal(data.Request.Labels, anchor.Data.Request.Labels) ||
				count+len(data.Members) > capacity || !compatibleNumbers(chosen, data.Request) {
				continue
			}
			newLow, newHigh := min(low, data.LowLevel), max(high, data.HighLevel)
			newGap := data.Request.MaxLevelGap
			if gap > 0 && (newGap == 0 || gap < newGap) {
				newGap = gap
			}
			if newGap > 0 && newHigh-newLow > newGap {
				continue
			}
			chosen = append(chosen, candidate)
			count += len(data.Members)
			low, high, gap = newLow, newHigh, newGap
			minimum = max(minimum, data.Request.MinPlayers)
		}
		if count == capacity || count >= minimum && now.Sub(anchor.Created) >= fillWait {
			return chosen
		}
	}
	return nil
}

func (m *Matchmaker) assign(ctx context.Context, tickets []*matchTicket, capacity int) error {
	first := tickets[0]
	request := first.Data.Request
	characters := make([]Character, 0, capacity)
	for _, ticket := range tickets {
		fresh, err := matchCharacters(ctx, m.store, ticket.Data.Leader, ticket.Data.Request, capacity)
		if err != nil {
			return m.assignmentFailed(ctx, first, RoomView{}, err)
		}
		if len(fresh) != len(ticket.Data.Members) {
			return m.assignmentFailed(ctx, first, RoomView{}, ErrConflict)
		}
		for slot, character := range fresh {
			if ticket.Data.Members[slot] != (admissionRef{Account: character.AccountID, Character: character.ID}) {
				return m.assignmentFailed(ctx, first, RoomView{}, ErrConflict)
			}
		}
		characters = append(characters, fresh...)
	}

	var room RoomView
	var err error
	if request.RoomID == "" {
		room, err = m.rooms.allocate(ctx, first.Data.Leader,
			CreateRoom{Name: "匹配房间", Mode: request.Mode, Unlisted: true, Labels: request.Labels}, "match-"+first.Batch, true)
	} else {
		room, err = m.rooms.lookup(ctx, request.RoomID)
	}
	if err != nil {
		return m.assignmentFailed(ctx, first, room, err)
	}
	if room.Mode != request.Mode || !matchesLabels(room.Labels, request.Labels) {
		return m.assignmentFailed(ctx, first, room, ErrInvalid)
	}
	grants, err := m.rooms.reserveMatch(ctx, room, characters)
	if err != nil {
		return m.assignmentFailed(ctx, first, room, err)
	}
	return m.complete(ctx, tickets, grants)
}

func (m *Matchmaker) assignmentFailed(ctx context.Context, first *matchTicket, room RoomView, cause error) error {
	if errors.Is(cause, ErrNotFound) || errors.Is(cause, ErrConflict) || errors.Is(cause, ErrInvalid) ||
		errors.Is(cause, ErrForbidden) || errors.Is(cause, netcode.ErrRoomFull) ||
		errors.Is(cause, netcode.ErrIdentityInUse) || errors.Is(cause, netcode.ErrRoomClosed) ||
		first.Data.Request.RoomID != "" && errors.Is(cause, netcode.ErrRoomLocked) {
		if first.Data.Request.RoomID == "" && room.ID != "" {
			m.rooms.closeAllocated(ctx, room)
		}
		_, err := m.store.db.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'failed' WHERE batch_id = ? AND match_state = 'allocating'`, first.Batch)
		return errors.Join(cause, err)
	}
	_, err := m.store.db.ExecContext(ctx, `UPDATE match_tickets SET retry_at = UTC_TIMESTAMP(6) + INTERVAL 2 SECOND
		WHERE batch_id = ? AND match_state = 'allocating'`, first.Batch)
	return errors.Join(cause, err)
}

func (m *Matchmaker) activeTicket(ctx context.Context, account string, clearReleased bool) (*matchTicket, int, error) {
	ticket, slot, err := m.ticketFor(ctx, account)
	if ticket == nil || err != nil || ticket.State != "matched" {
		return ticket, slot, err
	}
	if slot >= len(ticket.Data.Grants) {
		return nil, 0, ErrInvalid
	}
	grant := ticket.Data.Grants[slot]
	var held bool
	if m.rooms.directory != nil {
		held, err = m.rooms.directory.hasSeat(ctx, grant.Room.ID, grant.Character)
	} else if room, found := m.rooms.network.Room(grant.Room.ID); found {
		held = slices.ContainsFunc(room.Members(), func(member netcode.RoomMember) bool { return member.Principal == grant.Character })
	}
	if err != nil {
		return nil, 0, err
	}
	if held {
		return ticket, slot, nil
	}
	if clearReleased {
		_, err = m.store.db.ExecContext(ctx, `DELETE FROM match_ticket_members WHERE account_id = ? AND ticket_id = ?`, account, ticket.ID)
	}
	return nil, 0, err
}

func (m *Matchmaker) Current(ctx context.Context, account string) (MatchStatus, error) {
	ticket, slot, err := m.activeTicket(ctx, account, false)
	if err != nil {
		return MatchStatus{}, err
	}
	if ticket == nil {
		return MatchStatus{State: "idle"}, nil
	}
	return ticket.status(slot), nil
}

func (m *Matchmaker) Cancel(ctx context.Context, account string) error {
	return m.coordinate(ctx, 1, func() error {
		ticket, _, err := m.activeTicket(ctx, account, true)
		if ticket == nil || err != nil {
			return err
		}
		if ticket.State == "matched" || ticket.State == "allocating" {
			return ErrConflict
		}
		_, err = withTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM match_tickets WHERE id = ?`, ticket.ID); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, notifyMatch(ctx, tx, ticket)
		})
		return err
	})
}

func (m *Matchmaker) editParty(ctx context.Context, id string, edit func() error) error {
	return m.coordinate(ctx, 1, func() error {
		if err := m.prune(ctx); err != nil {
			return err
		}
		var allocating int
		if err := m.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM match_tickets WHERE party_id = ? AND match_state = 'allocating'`, id).
			Scan(&allocating); err != nil {
			return err
		}
		if allocating != 0 {
			return netcode.ErrRoomBusy
		}
		if err := edit(); err != nil {
			return err
		}
		_, err := m.store.db.ExecContext(ctx, `DELETE FROM match_tickets WHERE party_id = ? AND match_state = 'queued'`, id)
		return err
	})
}
