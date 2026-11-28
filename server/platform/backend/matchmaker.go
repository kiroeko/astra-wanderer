package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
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
	StringProperties  map[string]string       `json:"string_properties,omitempty"`
	StringFilters     map[string][]string     `json:"string_filters,omitempty"`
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

type matchFilter struct {
	key string
	NumericRange
}

type stringMatchFilter struct {
	key    string
	values []string
}

// Each queue pass reads the declared filters once. The compatibility checks
// below run for many pairs, including both directions for every selected party.
type searchParty struct {
	*matchTicket
	filters       []matchFilter
	stringFilters []stringMatchFilter
	minPlayers    int
	levelGap      int
}

func (p *searchParty) accepts(other *searchParty) bool {
	for _, filter := range p.filters {
		value, ok := other.Data.Request.NumericProperties[filter.key]
		if !ok || filter.Min != nil && value < *filter.Min || filter.Max != nil && value > *filter.Max {
			return false
		}
	}
	for _, filter := range p.stringFilters {
		value, exists := other.Data.Request.StringProperties[filter.key]
		if _, allowed := slices.BinarySearch(filter.values, value); !exists || !allowed {
			return false
		}
	}
	return true
}

func (p *searchParty) compatible(other *searchParty) bool {
	return p.accepts(other) && other.accepts(p)
}

func compatibleGroup(group []*searchParty, other *searchParty) bool {
	for _, member := range group {
		if !member.compatible(other) {
			return false
		}
	}
	return true
}

func sameMatchRequest(a, b MatchRequest) bool {
	return a.Mode == b.Mode && a.PartyID == b.PartyID && a.CharacterID == b.CharacterID && a.RoomID == b.RoomID &&
		a.Region == b.Region && a.MinPlayers == b.MinPlayers && a.MaxLevelGap == b.MaxLevelGap && maps.Equal(a.Labels, b.Labels) &&
		maps.Equal(a.StringProperties, b.StringProperties) && maps.EqualFunc(a.StringFilters, b.StringFilters, slices.Equal) &&
		maps.Equal(a.NumericProperties, b.NumericProperties) && maps.EqualFunc(a.NumericFilters, b.NumericFilters, func(left, right NumericRange) bool {
		return sameBound(left.Min, right.Min) && sameBound(left.Max, right.Max)
	})
}

type MatchStatus struct {
	ID           string             `json:"id"`
	Mode         string             `json:"mode"`
	State        string             `json:"state"`
	Players      int                `json:"players"`
	ExpiresAt    time.Time          `json:"expires_at"`
	Grant        *JoinGrant         `json:"grant,omitempty"`
	Confirmation *MatchConfirmation `json:"confirmation,omitempty"`
	Failure      string             `json:"failure,omitempty"`
}

type matchData struct {
	FormatVersion       uint32         `json:"format_version"`
	Leader              string         `json:"leader"`
	Request             MatchRequest   `json:"request"`
	Members             []admissionRef `json:"members"`
	Grants              []JoinGrant    `json:"grants,omitempty"`
	LowLevel            int            `json:"low_level"`
	HighLevel           int            `json:"high_level"`
	RoomPlan            *MatchRoomPlan `json:"room_plan,omitempty"`
	ConfirmationNext    string         `json:"confirmation_next_state,omitempty"`
	ConfirmationFailure string         `json:"confirmation_failure,omitempty"`
	DeclinedBy          string         `json:"confirmation_declined_by,omitempty"`
}

type matchTicket struct {
	ID, State, Batch string
	Created, Expires time.Time
	ConfirmUntil     sql.NullTime
	Confirmation     MatchConfirmation
	confirmationOpen bool
	Data             matchData
}

func (t *matchTicket) status(slot int) MatchStatus {
	status := MatchStatus{ID: t.ID, Mode: t.Data.Request.Mode, State: t.State, Players: len(t.Data.Members), ExpiresAt: t.Expires}
	switch t.State {
	case "confirming":
		confirmation := t.Confirmation
		confirmation.ID, confirmation.Deadline = t.Batch, t.ConfirmUntil.Time
		status.Confirmation = &confirmation
	case "preparing", "allocating":
		status.State = "queued"
	case "matched":
		if slot >= 0 && slot < len(t.Data.Grants) {
			status.Grant = &t.Data.Grants[slot]
		}
	case "failed":
		status.Failure = t.Data.ConfirmationFailure
	}
	return status
}

type Matchmaker struct {
	rooms         *Rooms
	store         *Store
	logger        *slog.Logger
	policyRunning sync.Map
	searchCursor  sync.Map // mode -> matchQueuePosition for the next bounded pass
	wake          chan struct{}
	started       atomic.Bool
	modeCursor    atomic.Uint64
}

func (m *Matchmaker) submit(ctx context.Context, user Identity, request MatchRequest) (MatchStatus, error) {
	mode, exists := m.rooms.modes[request.Mode]
	capacity := mode.Options.Config.MaxPlayers
	if !exists || !mode.validLabels(request.Labels) || !validMatchNumbers(mode, request) || request.PartyID != "" && request.CharacterID != "" ||
		request.MinPlayers < 0 || request.MinPlayers > capacity || request.MaxLevelGap < 0 || request.MaxLevelGap > 10_000 ||
		request.Region != "" && !ValidKey(request.Region, 24) {
		return MatchStatus{}, ErrInvalid
	}
	if mode.Parent != "" || mode.Persistent && request.RoomID == "" {
		return MatchStatus{}, ErrForbidden
	}
	if err := normalizeMatchStrings(mode, &request); err != nil {
		return MatchStatus{}, err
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
			level := 1
			if mode.MatchLevel != nil {
				level = min(max(1, mode.MatchLevel(character)), 10_000)
			}
			data.Members = append(data.Members, admissionRef{Account: character.AccountID, Character: character.ID})
			data.LowLevel, data.HighLevel = min(data.LowLevel, level), max(data.HighLevel, level)
		}
		if request.MaxLevelGap != 0 && data.HighLevel-data.LowLevel > request.MaxLevelGap {
			return ErrConflict
		}
		var now time.Time
		if err := m.store.db.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
			return err
		}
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
		if m.matchesInline() {
			if request.RoomID != "" {
				if err := m.assign(ctx, []*matchTicket{ticket}, capacity); err != nil {
					return err
				}
			} else if err := m.fill(ctx, request.Mode, capacity, now); err != nil {
				var policyErr *matchPolicyError
				if !errors.As(err, &policyErr) {
					return err
				}
				m.logger.Warn("Match policy did not complete", "error", err)
			}
		}
		result, err = m.Current(ctx, user.ID)
		return err
	})
	if err == nil && result.State == "queued" {
		m.requestSweep()
	}
	return result, err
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
	if !m.canSchedule() {
		return nil
	}
	return m.coordinate(ctx, 0, func() error {
		if !m.canSchedule() {
			return nil
		}
		if err := m.prune(ctx); err != nil {
			return err
		}
		var now time.Time
		if err := m.store.db.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
			return err
		}
		modes := m.rooms.Modes()
		if len(modes) == 0 {
			return nil
		}
		start := int((m.modeCursor.Add(1) - 1) % uint64(len(modes)))
		var delayed error
		for i := range modes {
			if !m.canSchedule() || ctx.Err() != nil {
				break
			}
			mode := modes[(i+start)%len(modes)]
			delayed = errors.Join(delayed, m.resumeBatch(ctx, mode))
			if m.canSchedule() && ctx.Err() == nil {
				delayed = errors.Join(delayed, m.fill(ctx, mode.Key, mode.Capacity, now))
			}
		}
		return errors.Join(delayed, ctx.Err())
	})
}

func (m *Matchmaker) resumeBatch(ctx context.Context, mode ModeView) error {
	var batch string
	err := m.store.db.QueryRowContext(ctx, `SELECT batch_id FROM match_tickets WHERE match_state IN ('preparing', 'allocating')
		AND mode_key = $1 AND retry_at <= statement_timestamp() ORDER BY retry_at, created_at, id LIMIT 1`, mode.Key).Scan(&batch)
	if IsMissing(err) {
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
	policy := m.rooms.modes[mode].Matchmaking
	start := 0
	if resume, ok := m.searchCursor.Load(mode); ok {
		start = resume.(matchQueuePosition).index(tickets)
	}
	var result matchSearchResult
	if policy.Compare == nil || len(tickets) < 2 {
		result, err = searchMatch(ctx, tickets, capacity, now, policy, start)
	} else {
		result, err = runMatchPolicy(ctx, m, mode, "compare", matchCompareTimeout, func(work context.Context) (matchSearchResult, error) {
			return searchMatch(work, tickets, capacity, now, policy, start)
		})
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if result.resume != nil {
		m.searchCursor.Store(mode, *result.resume)
	} else {
		m.searchCursor.Delete(mode)
	}
	chosen := result.group
	if len(chosen) == 0 {
		return nil
	}
	state := matchAssignmentState(policy)
	if err := m.beginBatch(ctx, chosen, state, policy.ConfirmationTimeout); err != nil {
		return err
	}
	if policy.ConfirmationTimeout != 0 {
		return nil
	}
	return m.assign(ctx, chosen, capacity)
}

func matchAssignmentState(policy MatchPolicy) string {
	if policy.OnGroupReady != nil {
		return "preparing"
	}
	return "allocating"
}

type matchLevels struct {
	low, high, gap int
}

func (l matchLevels) add(data *matchData, gap int) (matchLevels, bool) {
	l.low = min(l.low, data.LowLevel)
	l.high = max(l.high, data.HighLevel)
	l.gap = tightestMatchGap(l.gap, gap)
	return l, l.fits()
}

func (l matchLevels) fits() bool {
	return l.gap == unrestrictedMatchGap || l.high-l.low <= l.gap
}

type partySearch struct {
	path          []*searchParty
	fallback      []*searchParty
	fallbackSeats int
	reachable     []uint64
	probes        int
	remaining     int
	ctx           context.Context
	compare       MatchCompare
}

func (s *partySearch) spend(work int) bool {
	if work > s.remaining {
		s.remaining = 0
		return false
	}
	s.remaining -= work
	return true
}

// With an anchor already occupying at least one of at most 64 seats, all
// remaining seat counts fit in a 64-bit subset-sum mask. Bit k of suffix i
// says whether the parties from i onward could supply exactly k more seats.
func (s *partySearch) pack(pool []*searchParty, target int, levels matchLevels) bool {
	if !s.spend(len(pool)) || s.ctx.Err() != nil {
		return false
	}
	s.reachable[len(pool)] = 1
	for i := len(pool) - 1; i >= 0; i-- {
		mask := s.reachable[i+1]
		if pool[i].minPlayers <= target {
			mask |= mask << len(pool[i].Data.Members)
		}
		s.reachable[i] = mask
	}
	// FIFO packing with only party sizes visits at most len(pool) candidates.
	// Reserve a second linear pass plus a small fixed allowance for mutually
	// incompatible property or level constraints before yielding the DB lock.
	s.probes = 2*len(pool) + 64
	return s.pick(pool, 0, target-len(s.path[0].Data.Members), target, s.path[0].minPlayers, levels)
}

func (s *partySearch) pick(pool []*searchParty, start, seats, target, minimum int, levels matchLevels) bool {
	if seats == 0 {
		return true
	}
	for i := start; i < len(pool) && s.probes > 0 && s.reachable[i]&(uint64(1)<<seats) != 0; i++ {
		if !s.spend(1) || s.ctx.Err() != nil {
			return false
		}
		s.probes--
		t := pool[i]
		left := seats - len(t.Data.Members)
		if left < 0 || t.minPlayers > target || s.reachable[i+1]&(uint64(1)<<left) == 0 {
			continue
		}
		next, ok := levels.add(&t.Data, t.levelGap)
		// Every party in the pool has already passed the anchor's filters.
		if !ok {
			continue
		}
		if !s.spend(len(s.path) - 1) {
			return false
		}
		if !compatibleGroup(s.path[1:], t) {
			continue
		}
		if s.compare != nil && !s.compare(s.ctx, matchTicketView(t.matchTicket), MatchGroupView{s.path}) {
			continue
		}
		s.path = append(s.path, t)
		need := max(minimum, t.minPlayers)
		if left > 0 && target-left >= need && target-left > s.fallbackSeats {
			// Reuse an already legal partial group if a larger target takes
			// the rest of this anchor's allowance.
			s.fallback = append(s.fallback[:0], s.path...)
			s.fallbackSeats = target - left
		}
		if s.pick(pool, i+1, left, target, need, next) {
			return true
		}
		s.path = s.path[:len(s.path)-1]
	}
	return false
}

func matchPartyTickets(parties []*searchParty) []*matchTicket {
	result := make([]*matchTicket, len(parties))
	for i, party := range parties {
		result[i] = party.matchTicket
	}
	return result
}

func chooseMatch(tickets []*matchTicket, capacity int, now time.Time) []*matchTicket {
	return choosePolicyMatch(context.Background(), tickets, capacity, now, nil)
}

func choosePolicyMatch(ctx context.Context, tickets []*matchTicket, capacity int, now time.Time, compare MatchCompare) []*matchTicket {
	result, err := searchMatch(ctx, tickets, capacity, now, MatchPolicy{Compare: compare}, 0)
	if err != nil {
		return nil
	}
	return result.group
}

const (
	matchSweepWork  = 32 * 1024
	matchAnchorWork = 4 * 1024
)

type matchQueuePosition struct {
	created time.Time
	id      string
}

func (position matchQueuePosition) index(tickets []*matchTicket) int {
	first := sort.Search(len(tickets), func(i int) bool { return !tickets[i].Created.Before(position.created) })
	if first == len(tickets) {
		return 0 // The remaining tail was removed since the prior pass.
	}
	for i := first; i < len(tickets) && tickets[i].Created.Equal(position.created); i++ {
		if tickets[i].ID == position.id {
			return i
		}
	}
	return first
}

type matchSearchResult struct {
	group  []*matchTicket
	resume *matchQueuePosition
}

func completedMatch(ctx context.Context, group []*matchTicket) (matchSearchResult, error) {
	if err := ctx.Err(); err != nil {
		return matchSearchResult{}, err
	}
	return matchSearchResult{group: group}, nil
}

func searchMatch(ctx context.Context, tickets []*matchTicket, capacity int, now time.Time, policy MatchPolicy, start int) (matchSearchResult, error) {
	if err := ctx.Err(); err != nil {
		return matchSearchResult{}, err
	}
	if len(tickets) == 0 || capacity < 1 || capacity > 64 {
		return matchSearchResult{}, nil
	}
	if start == 0 && policy.Compare == nil {
		if prefix := fullMatchPrefix(tickets, capacity, now, policy.WaitStages); len(prefix) != 0 {
			return completedMatch(ctx, prefix)
		}
	}
	// Cheap impossibility check before scanning any anchor's compatibility.
	// This superset includes the anchor itself, so it can only overestimate.
	possibleSizes := uint64(1)
	partial := false
	filterCount, stringFilterCount := 0, 0
	for _, ticket := range tickets {
		if err := ctx.Err(); err != nil {
			return matchSearchResult{}, err
		}
		possibleSizes |= possibleSizes << len(ticket.Data.Members)
		players, _ := matchWaitRequirements(ticket, capacity, now.Sub(ticket.Created), policy.WaitStages)
		partial = partial || players < capacity
		filterCount += len(ticket.Data.Request.NumericFilters)
		stringFilterCount += len(ticket.Data.Request.StringFilters)
	}
	if !partial && capacity < 64 && possibleSizes&(uint64(1)<<capacity) == 0 {
		return matchSearchResult{}, nil
	}
	parties := make([]searchParty, len(tickets))
	filters := make([]matchFilter, 0, filterCount)
	stringFilters := make([]stringMatchFilter, 0, stringFilterCount)
	for i, ticket := range tickets {
		if err := ctx.Err(); err != nil {
			return matchSearchResult{}, err
		}
		start, stringStart := len(filters), len(stringFilters)
		for key, bounds := range ticket.Data.Request.NumericFilters {
			filters = append(filters, matchFilter{key, bounds})
		}
		for key, values := range ticket.Data.Request.StringFilters {
			stringFilters = append(stringFilters, stringMatchFilter{key, values})
		}
		players, gap := matchWaitRequirements(ticket, capacity, now.Sub(ticket.Created), policy.WaitStages)
		parties[i] = searchParty{matchTicket: ticket, filters: filters[start:], stringFilters: stringFilters[stringStart:],
			minPlayers: players, levelGap: gap}
	}
	index := newMatchCandidateIndex(ctx, parties)
	if index == nil {
		return matchSearchResult{}, ctx.Err()
	}
	search := partySearch{path: make([]*searchParty, 1, capacity), fallback: make([]*searchParty, 0, capacity),
		reachable: make([]uint64, len(tickets)+1), ctx: ctx, compare: policy.Compare}
	// The second half is scratch for retrying a constrained search in a different order.
	pool := make([]*searchParty, 0, len(tickets)*2)
	positions := make([]int, 0, len(tickets))
	remaining := matchSweepWork
	for visited := range parties {
		if err := ctx.Err(); err != nil {
			return matchSearchResult{}, err
		}
		first := (start + visited) % len(parties)
		anchor := &parties[first]
		data := &anchor.Data
		count := len(data.Members)
		levels := matchLevels{data.LowLevel, data.HighLevel, anchor.levelGap}
		if count == 0 || count > capacity || anchor.minPlayers > capacity || !levels.fits() {
			continue // persisted under an earlier room capacity
		}
		if count == capacity {
			return completedMatch(ctx, []*matchTicket{anchor.matchTicket})
		}
		minimum := max(count, anchor.minPlayers)
		age := now.Sub(anchor.Created)
		if minimum == capacity && possibleSizes&(uint64(1)<<(capacity-count)) == 0 {
			continue
		}
		// Give an anchor its full work allowance, then resume in FIFO order on
		// the next pass. A consistently difficult head cannot hide the tail.
		if remaining < matchAnchorWork {
			return matchSearchResult{resume: &matchQueuePosition{anchor.Created, anchor.ID}}, nil
		}
		search.remaining = matchAnchorWork
		search.path[0] = anchor
		search.fallback = search.fallback[:0]
		search.fallbackSeats = 0
		if minimum == count {
			search.fallback = append(search.fallback, anchor)
			search.fallbackSeats = count
		}
		pool = pool[:0]
		total := count
		var candidateWork int
		positions, candidateWork = index.candidates(first, positions[:0])
		if !search.spend(1 + candidateWork) {
			remaining -= matchAnchorWork
			continue
		}
		for _, j := range positions {
			if err := ctx.Err(); err != nil {
				return matchSearchResult{}, err
			}
			candidate := &parties[j]
			other := &candidate.Data
			if len(other.Members) == 0 || count+len(other.Members) > capacity || candidate.minPlayers > capacity ||
				other.Request.Region != data.Request.Region {
				continue
			}
			if len(data.Request.Labels) != len(other.Request.Labels) || len(data.Request.Labels) > 0 && !maps.Equal(data.Request.Labels, other.Request.Labels) {
				continue
			}
			if _, ok := levels.add(other, candidate.levelGap); !ok || !anchor.compatible(candidate) {
				continue
			}
			pool = append(pool, candidate)
			total += len(other.Members)
		}

		for target := min(total, capacity); target >= minimum && target >= search.fallbackSeats && search.remaining > 0; target-- {
			if target == count {
				break
			}
			if search.pack(pool, target, levels) {
				return completedMatch(ctx, matchPartyTickets(search.path))
			}
			if err := ctx.Err(); err != nil {
				return matchSearchResult{}, err
			}
			if search.probes == 0 && search.remaining > 0 && len(pool) > 1 && age >= time.Second {
				// Keep the oldest anchor. A static queue gets a new secondary
				// search order on later sweeps rather than repeating a cutoff.
				offset := int(age/time.Second) % len(pool)
				if offset > 0 {
					rotated := append(pool, pool[:offset]...)[offset:]
					if search.pack(rotated, target, levels) {
						return completedMatch(ctx, matchPartyTickets(search.path))
					}
				}
			}
		}
		if len(search.fallback) != 0 {
			return completedMatch(ctx, matchPartyTickets(search.fallback))
		}
		remaining -= matchAnchorWork - search.remaining
	}
	return matchSearchResult{}, ctx.Err()
}

// An unconstrained full prefix is already the first possible FIFO result.
// Let readily fillable rooms skip projecting and indexing the remaining queue.
func fullMatchPrefix(tickets []*matchTicket, capacity int, now time.Time, stages []MatchWaitStage) []*matchTicket {
	first := &tickets[0].Data.Request
	levels := matchLevels{tickets[0].Data.LowLevel, tickets[0].Data.HighLevel, unrestrictedMatchGap}
	seats := 0
	for i, ticket := range tickets {
		data := &ticket.Data
		request := &data.Request
		players, gap := matchWaitRequirements(ticket, capacity, now.Sub(ticket.Created), stages)
		if len(data.Members) == 0 || players > capacity || seats+len(data.Members) > capacity ||
			request.Region != first.Region || !maps.Equal(request.Labels, first.Labels) {
			return nil
		}
		var fits bool
		levels, fits = levels.add(data, gap)
		if !fits {
			return nil
		}
		if i == 0 && len(data.Members) == capacity {
			return tickets[:1]
		}
		if len(request.NumericFilters) != 0 || len(request.StringFilters) != 0 {
			return nil
		}
		seats += len(data.Members)
		if seats == capacity {
			return tickets[:i+1]
		}
	}
	return nil
}

func (m *Matchmaker) assign(ctx context.Context, tickets []*matchTicket, capacity int) error {
	if !m.canSchedule() {
		return errHostUnavailable
	}
	first := tickets[0]
	request := first.Data.Request
	characters := make([]Character, 0, capacity)
	for _, ticket := range tickets {
		fresh, err := matchCharacters(ctx, m.store, ticket.Data.Leader, ticket.Data.Request, capacity)
		if err != nil {
			return m.assignmentFailed(ctx, tickets, RoomView{}, err)
		}
		if len(fresh) != len(ticket.Data.Members) {
			return m.assignmentFailed(ctx, tickets, RoomView{}, ErrConflict)
		}
		for slot, character := range fresh {
			if ticket.Data.Members[slot] != (admissionRef{Account: character.AccountID, Character: character.ID}) {
				return m.assignmentFailed(ctx, tickets, RoomView{}, ErrConflict)
			}
		}
		characters = append(characters, fresh...)
	}

	var expired bool
	if err := m.store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM match_tickets
		WHERE batch_id = $1 AND match_state IN ('preparing', 'allocating') AND expires_at <= statement_timestamp())`, first.Batch).Scan(&expired); err != nil {
		return err
	}
	if expired {
		return m.assignmentFailed(ctx, tickets, RoomView{}, ErrNotFound)
	}
	if first.State == "preparing" {
		if err := m.readyBatch(ctx, tickets); err != nil {
			return err
		}
	}
	if !m.canSchedule() {
		return errHostUnavailable
	}
	roomID := first.destinationRoom()
	var room RoomView
	var err error
	if roomID == "" {
		name := "匹配房间"
		if first.Data.RoomPlan != nil && first.Data.RoomPlan.RoomName != "" {
			name = first.Data.RoomPlan.RoomName
		}
		room, err = m.rooms.allocateRoom(ctx, first.Data.Leader,
			CreateRoom{Name: name, Mode: request.Mode, Unlisted: true, Labels: request.Labels}, "match-"+first.Batch, true, "", request.Region)
	} else {
		room, err = m.rooms.lookup(ctx, roomID)
	}
	if err != nil {
		return m.assignmentFailed(ctx, tickets, room, err)
	}
	if room.Mode != request.Mode || !matchesLabels(room.Labels, request.Labels) {
		return m.assignmentFailed(ctx, tickets, room, ErrInvalid)
	}
	if !m.canSchedule() {
		return errHostUnavailable
	}
	grants, err := m.rooms.reserveMatch(ctx, room, characters)
	if err != nil {
		return m.assignmentFailed(ctx, tickets, room, err)
	}
	return m.complete(ctx, tickets, grants)
}

func (m *Matchmaker) assignmentFailed(ctx context.Context, tickets []*matchTicket, room RoomView, cause error) error {
	first := tickets[0]
	roomID := first.destinationRoom()
	var update error
	if errors.Is(cause, ErrNotFound) || errors.Is(cause, ErrConflict) || errors.Is(cause, ErrInvalid) ||
		errors.Is(cause, ErrForbidden) || errors.Is(cause, netcode.ErrRoomFull) ||
		errors.Is(cause, netcode.ErrIdentityInUse) || errors.Is(cause, netcode.ErrRoomClosed) ||
		roomID != "" && errors.Is(cause, netcode.ErrRoomLocked) {
		if roomID == "" && room.ID != "" {
			update = m.rooms.closeAllocated(ctx, room)
		}
		update = errors.Join(update, m.failMatchBatch(ctx, tickets))
	} else {
		update = m.delayMatchBatch(ctx, first.Batch)
	}
	if update != nil || first.Data.RoomPlan == nil {
		return errors.Join(cause, update)
	}
	return &matchPolicyError{first.Data.Request.Mode, "room-plan", cause}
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
	} else if room, found := m.rooms.localRoom(grant.Room.ID); found {
		held = slices.ContainsFunc(room.Members(), func(member netcode.RoomMember) bool { return member.Principal == grant.Character })
	}
	if err != nil {
		return nil, 0, err
	}
	if held {
		return ticket, slot, nil
	}
	if clearReleased {
		_, err = m.store.db.ExecContext(ctx, `DELETE FROM match_ticket_members WHERE account_id = $1 AND ticket_id = $2`, account, ticket.ID)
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
	return m.cancel(ctx, account, "")
}

// CancelTicket cancels only the caller's specified ticket. A stale request
// cannot cancel a different ticket created by a later matchmaking request.
func (m *Matchmaker) CancelTicket(ctx context.Context, account, id string) error {
	if !ValidKey(id, 64) {
		return ErrInvalid
	}
	return m.cancel(ctx, account, id)
}

func (m *Matchmaker) cancel(ctx context.Context, account, id string) error {
	return m.coordinate(ctx, 1, func() error {
		ticket, _, err := m.activeTicket(ctx, account, true)
		if err != nil {
			return err
		}
		if id != "" && (ticket == nil || ticket.ID != id) {
			return ErrNotFound
		}
		if ticket == nil {
			return nil
		}
		if ticket.State == "matched" || ticket.State == "allocating" {
			return ErrConflict
		}
		if ticket.State == "confirming" {
			if ticket.confirmationOpen {
				return m.resolveConfirmation(ctx, ticket.Batch, ticket.ID, account, true)
			}
			if err := m.resolveConfirmation(ctx, ticket.Batch, "", "", false); err != nil {
				return err
			}
			ticket, _, err = m.activeTicket(ctx, account, true)
			if err != nil || ticket == nil {
				return err
			}
		}
		_, err = InTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
			if ticket.State == "preparing" {
				if err := requeueUnallocatedPeers(ctx, tx, ticket); err != nil {
					return struct{}{}, err
				}
			}
			deleted, err := tx.ExecContext(ctx, `DELETE FROM match_tickets WHERE id = $1 AND match_state = $2
				AND COALESCE(batch_id, '') = $3`, ticket.ID, ticket.State, ticket.Batch)
			if err := expectMatchChanges(deleted, err, 1); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, notifyMatch(ctx, tx, ticket)
		})
		return err
	})
}

func (m *Matchmaker) withEditableParty(ctx context.Context, id string, edit func() error) error {
	return m.coordinate(ctx, 1, func() error {
		if err := m.prune(ctx); err != nil {
			return err
		}
		var allocating int
		if err := m.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM match_tickets WHERE party_id = $1
			AND match_state IN ('confirming', 'preparing', 'allocating')`, id).
			Scan(&allocating); err != nil {
			return err
		}
		if allocating != 0 {
			return netcode.ErrRoomBusy
		}
		return edit()
	})
}
