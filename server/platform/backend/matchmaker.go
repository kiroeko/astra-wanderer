package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/gameaccess"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func sameBound(a, b *float64) bool { return a == b || a != nil && b != nil && *a == *b }

func validMatchNumbers(mode Mode, request matchmaking.Request) bool {
	if request.RoomID != "" && (len(request.NumericProperties) > 0 || len(request.NumericFilters) > 0) {
		return false
	}
	for key, value := range request.NumericProperties {
		if !slices.Contains(mode.NumericProperties, key) || !matchmaking.Finite(value) {
			return false
		}
	}
	for key, bounds := range request.NumericFilters {
		if !slices.Contains(mode.NumericProperties, key) || !bounds.Valid() {
			return false
		}
	}
	return true
}

type matchFilter struct {
	key string
	matchmaking.NumericRange
}

type stringMatchFilter struct {
	key    string
	values []string
}

// Each queue pass reads the declared filters once. The compatibility checks
// below run for many pairs, including both directions for every selected party.
type searchParty struct {
	*matchmaking.Ticket
	filters       []matchFilter
	stringFilters []stringMatchFilter
	minPlayers    int
	levelGap      int
}

func (p *searchParty) indexFilters(numeric []matchFilter, strings []stringMatchFilter) ([]matchFilter, []stringMatchFilter) {
	start, stringStart := len(numeric), len(strings)
	for key, bounds := range p.Data.Request.NumericFilters {
		numeric = append(numeric, matchFilter{key, bounds})
	}
	for key, values := range p.Data.Request.StringFilters {
		strings = append(strings, stringMatchFilter{key, values})
	}
	p.filters, p.stringFilters = numeric[start:], strings[stringStart:]
	return numeric, strings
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

func sameMatchRequest(a, b matchmaking.Request) bool {
	return a.Mode == b.Mode && a.PartyID == b.PartyID && a.CharacterID == b.CharacterID && a.RoomID == b.RoomID &&
		a.Region == b.Region && a.MinPlayers == b.MinPlayers && a.MaxLevelGap == b.MaxLevelGap && maps.Equal(a.Labels, b.Labels) &&
		maps.Equal(a.StringProperties, b.StringProperties) && maps.EqualFunc(a.StringFilters, b.StringFilters, slices.Equal) &&
		maps.Equal(a.NumericProperties, b.NumericProperties) && maps.EqualFunc(a.NumericFilters, b.NumericFilters, func(left, right matchmaking.NumericRange) bool {
		return sameBound(left.Min, right.Min) && sameBound(left.Max, right.Max)
	})
}

type Matchmaker struct {
	rooms                   *Rooms
	db                      *sql.DB
	members                 MatchMembers
	bindPartyDeviceSessions bool
	settings                func(context.Context) (MatchQueueSettings, error)
	logger                  *slog.Logger
	policyRunning           sync.Map
	queueStats              matchQueueStats
	wake                    chan struct{}
	started                 atomic.Bool
	modeCursor              atomic.Uint64
	modeWorkers             atomic.Int32
}

type MatchMembers func(ctx context.Context, leader string, request matchmaking.Request, capacity int) ([]Character, error)

type MatchQueueSettings struct {
	MaxGroups  int
	TicketLife time.Duration
}

// NewMatchmaker builds the durable scheduler without mounting routes or
// starting workers. Member lookup supplies the game's participant rules.
func NewMatchmaker(db *sql.DB, rooms *Rooms, members MatchMembers,
	settings func(context.Context) (MatchQueueSettings, error), logger *slog.Logger) (*Matchmaker, error) {
	if db == nil || rooms == nil || members == nil || settings == nil ||
		!rooms.node.Role.AllowsRooms() && rooms.directory == nil {
		return nil, ErrInvalid
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Matchmaker{rooms: rooms, db: db, members: members, settings: settings, logger: logger, wake: make(chan struct{}, 1)}, nil
}

func (m *Matchmaker) Submit(ctx context.Context, user Identity, request matchmaking.Request) (matchmaking.Status, error) {
	mode, exists := m.rooms.modes[request.Mode]
	capacity := mode.Options.Config.MaxPlayers
	if !exists || !mode.validLabels(request.Labels) || !validMatchNumbers(mode, request) || request.PartyID != "" && request.CharacterID != "" ||
		request.MinPlayers < 0 || request.MinPlayers > capacity || request.MaxLevelGap < 0 || request.MaxLevelGap > 10_000 ||
		request.Region != "" && !ValidKey(request.Region, 24) {
		return matchmaking.Status{}, ErrInvalid
	}
	if mode.Parent != "" || mode.Persistent && request.RoomID == "" {
		return matchmaking.Status{}, ErrForbidden
	}
	if mode.PlayerEntry == WorldPlayerRoom || mode.PlayerEntry == ActivityPlayerRoom &&
		(mode.ActivityPlayers < 2 || request.RoomID != "" || request.MinPlayers != 0 && request.MinPlayers != mode.ActivityPlayers) {
		return matchmaking.Status{}, ErrForbidden
	}
	if mode.Matchmaking.IndividualOnly && request.PartyID != "" {
		return matchmaking.Status{}, ErrForbidden
	}
	if err := normalizeMatchStrings(mode, &request); err != nil {
		return matchmaking.Status{}, err
	}
	if request.MinPlayers == 0 {
		request.MinPlayers = capacity
		if mode.PlayerEntry == ActivityPlayerRoom {
			request.MinPlayers = mode.ActivityPlayers
		}
	}
	var result matchmaking.Status
	var inserted *matchmaking.Ticket
	err := m.coordinate(ctx, 1, func() error {
		if err := m.queue().Prune(ctx); err != nil {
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
			result = existing.Status(slot)
			return nil
		}
		if !mode.activityOpenAt(time.Now()) {
			return ErrActivityClosed
		}
		if m.rooms.directory == nil && m.rooms.Draining() {
			return netcode.ErrRoomLocked
		}
		if err := admission.Check(ctx, m.db, mode.Key); err != nil {
			return err
		}
		count, err := m.queue().CountMode(ctx, request.Mode)
		if err != nil {
			return err
		}
		settings, err := m.settings(ctx)
		if err != nil {
			return err
		}
		if count >= settings.MaxGroups {
			return netcode.ErrRoomBusy
		}
		characters, err := m.members(ctx, user.ID, request, capacity)
		if err != nil {
			return err
		}
		data := matchmaking.TicketData{FormatVersion: 1, Leader: user.ID, Request: request, LowLevel: 10_000}
		for _, character := range characters {
			if mode.ValidateMatchMember != nil {
				if err := mode.ValidateMatchMember(ctx, character); err != nil {
					return err
				}
			}
			if old, _, err := m.activeTicket(ctx, character.AccountID, true); err != nil {
				return err
			} else if old != nil {
				return ErrConflict
			}
			level := 1
			if mode.MatchLevel != nil {
				level = min(max(1, mode.MatchLevel(character)), 10_000)
			}
			if character.AccountID == user.ID {
				character.roomAccess = roomAccessFor(user)
			} else if m.bindPartyDeviceSessions {
				session, err := gameaccess.CurrentDevice(ctx, m.db, character.AccountID, "")
				if err != nil {
					return err
				}
				if session == "" {
					return ErrConflict
				}
				character.roomAccess = &admission.AccessRef{Session: session}
			}
			data.Members = append(data.Members, admissionMember(character))
			data.LowLevel, data.HighLevel = min(data.LowLevel, level), max(data.HighLevel, level)
		}
		if request.MaxLevelGap != 0 && data.HighLevel-data.LowLevel > request.MaxLevelGap {
			return ErrConflict
		}
		access, err := admission.NewSeats(m.db).CheckAccess(ctx, data.Members)
		if err != nil {
			return seatError(err)
		}
		for index, state := range access {
			data.Members[index].RoomAccess = &admission.AccessRef{Session: state.Session, Generation: &state.Generation}
		}
		now, err := m.queue().Now(ctx)
		if err != nil {
			return err
		}
		lifetime := settings.TicketLife
		ticket := &matchmaking.Ticket{ID: rand.Text(), State: "queued", Created: now, Expires: now.Add(lifetime), Data: data}
		if request.RoomID != "" {
			room, err := m.rooms.lookup(ctx, request.RoomID)
			if err != nil {
				return err
			}
			if room.Mode != request.Mode || !roomdirectory.MatchesLabels(room.Labels, request.Labels) {
				return ErrInvalid
			}
			ticket.State, ticket.Batch = "allocating", ticket.ID
		}
		if err := m.queue().Insert(ctx, ticket); err != nil {
			return err
		}
		inserted, result = ticket, ticket.Status(0)
		return nil
	})
	if err != nil || inserted == nil {
		return result, err
	}
	if m.matchesInline() {
		err = m.inlineMatch(ctx, mode, inserted.Batch, inserted.Created)
		var policyErr *matchPolicyError
		if errors.As(err, &policyErr) {
			m.logger.Warn("Match policy did not complete", "error", err)
			err = nil
		}
		if err != nil {
			return matchmaking.Status{}, err
		}
		result, err = m.Current(ctx, user.ID)
	}
	if result.State == "queued" || result.State == "allocating" {
		m.requestSweep()
	}
	return result, err
}

func (store *Store) matchCharacters(ctx context.Context, leader string, request matchmaking.Request, capacity int) ([]Character, error) {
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

func (m *Matchmaker) placeMatchBatch(ctx context.Context, mode, batch string, capacity int) error {
	tickets, err := m.queue().Candidates(ctx, mode, batch)
	if err != nil || len(tickets) == 0 {
		return err
	}
	return m.assign(ctx, tickets, capacity)
}

func (m *Matchmaker) fill(ctx context.Context, mode string, capacity int, now time.Time) (bool, error) {
	tickets, err := m.queue().Candidates(ctx, mode, "")
	if err != nil || len(tickets) == 0 {
		return false, err
	}
	policy := m.rooms.modes[mode].Matchmaking
	position, err := m.queue().Position(ctx, mode)
	if err != nil {
		return false, err
	}
	start := 0
	if position != nil {
		start = position.Index(tickets)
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
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	chosen := result.group
	if len(chosen) == 0 {
		if position != nil || result.resume != nil {
			return false, m.queue().SavePosition(ctx, mode, result.resume)
		}
		return false, nil
	}
	claimed, err := m.claimMatchGroups(ctx, [][]*matchmaking.Ticket{chosen}, policy, nil)
	if err != nil || !claimed {
		return false, err
	}
	if position != nil || result.resume != nil {
		if err := m.queue().SavePosition(ctx, mode, result.resume); err != nil {
			return true, err // The committed batch remains available for a later placement pass.
		}
	}
	if policy.ConfirmationTimeout != 0 {
		return true, nil
	}
	return true, m.assign(ctx, chosen, capacity)
}

func (m *Matchmaker) claimMatchGroups(ctx context.Context, groups [][]*matchmaking.Ticket, policy MatchPolicy, resume *matchmaking.QueuePosition) (bool, error) {
	if policy.ConfirmationTimeout != 0 && m.rooms != nil {
		eligible, err := m.recheckMatchProposals(ctx, groups)
		if err != nil || !eligible {
			return false, err
		}
	}
	var authorize func(context.Context, *sql.Tx) error
	if m.rooms != nil {
		mode := m.rooms.modes[groups[0][0].Data.Request.Mode]
		if mode.AuthorizeMatchProposal != nil {
			var accounts []string
			for _, group := range groups {
				for _, ticket := range group {
					for _, member := range ticket.Data.Members {
						accounts = append(accounts, member.Account)
					}
				}
			}
			authorize = func(ctx context.Context, tx *sql.Tx) error {
				return mode.AuthorizeMatchProposal(ctx, tx, accounts)
			}
		}
	}
	claim, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	err := m.coordinate(claim, 1, func() error {
		return m.queue().BeginGroups(claim, groups, matchAssignmentState(policy), policy.ConfirmationTimeout, resume, authorize)
	})
	var rejected *matchmaking.ProposalRejected
	if errors.As(err, &rejected) && rejectedMatchMember(err) {
		for _, group := range groups {
			for _, ticket := range group {
				if slices.ContainsFunc(ticket.Data.Members, func(member admission.Member) bool { return member.Account == rejected.Account }) {
					err = m.queue().FailQueued(ctx, ticket)
					if errors.Is(err, matchmaking.ErrConflict) {
						err = nil
					}
					return false, err
				}
			}
		}
	}
	if errors.Is(err, admission.ErrPaused) || errors.Is(err, ErrConflict) || errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return false, nil // A mode pause or another short state change won the turn.
	}
	return err == nil, err
}

func (m *Matchmaker) recheckMatchProposals(ctx context.Context, groups [][]*matchmaking.Ticket) (bool, error) {
	for _, group := range groups {
		for _, ticket := range group {
			mode := m.rooms.modes[ticket.Data.Request.Mode]
			if mode.ValidateMatchMember == nil {
				continue
			}
			members, err := m.members(ctx, ticket.Data.Leader, ticket.Data.Request, mode.Options.Config.MaxPlayers)
			if err == nil && len(members) != len(ticket.Data.Members) {
				err = ErrConflict
			}
			for i := 0; err == nil && i < len(members); i++ {
				if previous := ticket.Data.Members[i]; members[i].AccountID != previous.Account || members[i].ID != previous.Character {
					err = ErrConflict
					break
				}
				err = mode.ValidateMatchMember(ctx, members[i])
			}
			if err == nil {
				continue
			}
			if !rejectedMatchMember(err) {
				return false, err
			}
			err = m.queue().FailQueued(ctx, ticket)
			if errors.Is(err, matchmaking.ErrConflict) {
				err = nil
			}
			return false, err
		}
	}
	return true, nil
}

func rejectedMatchMember(err error) bool {
	var problem *HTTPError
	return errors.Is(err, ErrNotFound) || errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalid) ||
		errors.Is(err, ErrForbidden) || errors.Is(err, ErrUnauthorized) || errors.As(err, &problem) &&
		(problem.Status == http.StatusForbidden || problem.Status == http.StatusConflict || problem.Status == http.StatusNotFound)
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

func (l matchLevels) add(data *matchmaking.TicketData, gap int) (matchLevels, bool) {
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
	searchUntil   time.Time
}

func (s *partySearch) spend(work int) bool {
	if work > s.remaining || s.timeSpent() {
		s.remaining = 0
		return false
	}
	s.remaining -= work
	return true
}

func (s *partySearch) timeSpent() bool {
	return !s.searchUntil.IsZero() && !time.Now().Before(s.searchUntil)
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
		if s.compare != nil && !s.compare(s.ctx, matchTicketView(t.Ticket), MatchGroupView{s.path}) {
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

func matchPartyTickets(parties []*searchParty) []*matchmaking.Ticket {
	result := make([]*matchmaking.Ticket, len(parties))
	for i, party := range parties {
		result[i] = party.Ticket
	}
	return result
}

func chooseMatch(tickets []*matchmaking.Ticket, capacity int, now time.Time) []*matchmaking.Ticket {
	return choosePolicyMatch(context.Background(), tickets, capacity, now, nil)
}

func choosePolicyMatch(ctx context.Context, tickets []*matchmaking.Ticket, capacity int, now time.Time, compare MatchCompare) []*matchmaking.Ticket {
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

type matchSearchResult struct {
	group  []*matchmaking.Ticket
	resume *matchmaking.QueuePosition
}

func searchMatch(ctx context.Context, tickets []*matchmaking.Ticket, capacity int, now time.Time, policy MatchPolicy, start int) (matchSearchResult, error) {
	if err := ctx.Err(); err != nil {
		return matchSearchResult{}, err
	}
	if len(tickets) == 0 || capacity < 1 || capacity > 64 {
		return matchSearchResult{}, nil
	}
	var searchUntil time.Time
	if policy.Compare != nil {
		// Leave time for a responsive callback to return a durable resume point
		// before the outer hook watchdog abandons an unresponsive search.
		searchUntil = time.Now().Add(matchCompareTimeout - 15*time.Millisecond)
	}
	complete := func(group []*matchmaking.Ticket, anchor int) (matchSearchResult, error) {
		if err := ctx.Err(); err != nil {
			return matchSearchResult{}, err
		}
		result := matchSearchResult{group: group}
		if (start != 0 || len(tickets) > 1024) && anchor+1 < len(tickets) {
			next := tickets[anchor+1]
			result.resume = &matchmaking.QueuePosition{Created: next.Created, ID: next.ID}
		}
		return result, nil
	}
	if start == 0 && policy.Compare == nil {
		if prefix := fullMatchPrefix(tickets, capacity, now, policy.WaitStages); len(prefix) != 0 {
			return complete(prefix, len(prefix)-1)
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
		players, gap := matchWaitRequirements(ticket, capacity, now.Sub(ticket.Created), policy.WaitStages)
		parties[i] = searchParty{Ticket: ticket, minPlayers: players, levelGap: gap}
		filters, stringFilters = parties[i].indexFilters(filters, stringFilters)
	}
	index := newMatchCandidateIndex(ctx, parties)
	if index == nil {
		return matchSearchResult{}, ctx.Err()
	}
	search := partySearch{path: make([]*searchParty, 1, capacity), fallback: make([]*searchParty, 0, capacity),
		reachable: make([]uint64, len(tickets)+1), ctx: ctx, compare: policy.Compare, searchUntil: searchUntil}
	// The second half is scratch for retrying a constrained search in a different order.
	pool := make([]*searchParty, 0, len(tickets)*2)
	positions := make([]int, 0, len(tickets))
	remaining := matchSweepWork
	anchorBudget := matchAnchorWork
	if len(tickets) > 1024 {
		// The larger mode snapshot needs room to traverse a broad posting and
		// still pack a group. Work remains bounded by the admitted mode size.
		anchorBudget = matchAnchorWork + 3*len(tickets)
		remaining = max(remaining, 12*anchorBudget)
	}
	for visited := range parties {
		if err := ctx.Err(); err != nil {
			return matchSearchResult{}, err
		}
		first := (start + visited) % len(parties)
		anchor := &parties[first]
		if visited != 0 && search.timeSpent() {
			return matchSearchResult{resume: &matchmaking.QueuePosition{Created: anchor.Created, ID: anchor.ID}}, nil
		}
		data := &anchor.Data
		count := len(data.Members)
		levels := matchLevels{data.LowLevel, data.HighLevel, anchor.levelGap}
		if count == 0 || count > capacity || anchor.minPlayers > capacity || !levels.fits() {
			continue // persisted under an earlier room capacity
		}
		if count == capacity {
			return complete([]*matchmaking.Ticket{anchor.Ticket}, first)
		}
		minimum := max(count, anchor.minPlayers)
		age := now.Sub(anchor.Created)
		if minimum == capacity && possibleSizes&(uint64(1)<<(capacity-count)) == 0 {
			continue
		}
		// Give an anchor its full work allowance, then resume in FIFO order on
		// the next pass. A consistently difficult head cannot hide the tail.
		if remaining < anchorBudget {
			return matchSearchResult{resume: &matchmaking.QueuePosition{Created: anchor.Created, ID: anchor.ID}}, nil
		}
		search.remaining = anchorBudget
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
			remaining -= anchorBudget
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
				return complete(matchPartyTickets(search.path), first)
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
						return complete(matchPartyTickets(search.path), first)
					}
				}
			}
		}
		if len(search.fallback) != 0 {
			return complete(matchPartyTickets(search.fallback), first)
		}
		remaining -= anchorBudget - search.remaining
	}
	return matchSearchResult{}, ctx.Err()
}

// An unconstrained full prefix is already the first possible FIFO result.
// Let readily fillable rooms skip projecting and indexing the remaining queue.
func fullMatchPrefix(tickets []*matchmaking.Ticket, capacity int, now time.Time, stages []MatchWaitStage) []*matchmaking.Ticket {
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

func (m *Matchmaker) assign(ctx context.Context, tickets []*matchmaking.Ticket, capacity int) error {
	if !m.canSchedule() {
		return roomdirectory.ErrUnavailable
	}
	first := tickets[0]
	request := first.Data.Request
	mode := m.rooms.modes[request.Mode]
	characters := make([]Character, 0, capacity)
	for _, ticket := range tickets {
		fresh, err := m.members(ctx, ticket.Data.Leader, ticket.Data.Request, capacity)
		if err != nil {
			return m.assignmentFailed(ctx, tickets, roomdirectory.RoomView{}, err)
		}
		if len(fresh) != len(ticket.Data.Members) {
			return m.assignmentFailed(ctx, tickets, roomdirectory.RoomView{}, ErrConflict)
		}
		for slot, character := range fresh {
			if mode.ValidateMatchMember != nil {
				if err := mode.ValidateMatchMember(ctx, character); err != nil {
					return m.assignmentFailed(ctx, tickets, roomdirectory.RoomView{}, err)
				}
			}
			member := ticket.Data.Members[slot]
			if member.Account != character.AccountID || member.Character != character.ID {
				return m.assignmentFailed(ctx, tickets, roomdirectory.RoomView{}, ErrConflict)
			}
			fresh[slot].roomAccess = member.RoomAccess
			if mode.ConfirmMatchMember != nil {
				fresh[slot].matchBatch = first.Batch
			}
		}
		characters = append(characters, fresh...)
	}

	expired, err := m.queue().BatchExpired(ctx, first.Batch)
	if err != nil {
		return err
	}
	if expired {
		return m.assignmentFailed(ctx, tickets, roomdirectory.RoomView{}, ErrNotFound)
	}
	if first.State == "preparing" {
		if err := m.readyBatch(ctx, tickets); err != nil {
			return err
		}
	}
	if !m.canSchedule() {
		return roomdirectory.ErrUnavailable
	}
	roomID := first.DestinationRoom()
	activitySeats := mode.activitySeats(len(characters))
	var room roomdirectory.RoomView
	if roomID == "" {
		name := "匹配房间"
		if mode.PlayerEntry == ActivityPlayerRoom && validName(mode.Name) {
			name = mode.Name
		}
		if first.Data.RoomPlan != nil && first.Data.RoomPlan.RoomName != "" {
			name = first.Data.RoomPlan.RoomName
		}
		room, err = m.rooms.allocateRoom(ctx, first.Data.Leader,
			roomdirectory.CreateRoom{Name: name, Mode: request.Mode, Unlisted: true, Labels: request.Labels},
			"match-"+first.Batch, true, "", request.Region, activitySeats)
	} else {
		room, err = m.rooms.lookup(ctx, roomID)
	}
	if err != nil {
		return m.assignmentFailed(ctx, tickets, room, err)
	}
	if room.Mode != request.Mode || !roomdirectory.MatchesLabels(room.Labels, request.Labels) ||
		activitySeats != 0 && room.Capacity != activitySeats {
		return m.assignmentFailed(ctx, tickets, room, ErrInvalid)
	}
	if !m.canSchedule() {
		return roomdirectory.ErrUnavailable
	}
	grants, err := m.rooms.reserveMatch(ctx, room, characters)
	if err != nil {
		return m.assignmentFailed(ctx, tickets, room, err)
	}
	return m.complete(ctx, tickets, grants)
}

func (m *Matchmaker) assignmentFailed(ctx context.Context, tickets []*matchmaking.Ticket, room roomdirectory.RoomView, cause error) error {
	if errors.Is(cause, admission.ErrPaused) {
		return nil // The existing batch can continue on resume until its original deadline.
	}
	first := tickets[0]
	roomID := first.DestinationRoom()
	var update error
	mutate := func(work func() error) error {
		if first.State == "preparing" {
			return m.coordinate(ctx, 1, work)
		}
		return work()
	}
	if rejectedMatchMember(cause) || errors.Is(cause, netcode.ErrRoomFull) ||
		errors.Is(cause, netcode.ErrIdentityInUse) || errors.Is(cause, netcode.ErrRoomClosed) ||
		roomID != "" && errors.Is(cause, netcode.ErrRoomLocked) {
		if roomID == "" && room.ID != "" {
			update = m.rooms.closeAllocated(ctx, room)
		}
		update = errors.Join(update, mutate(func() error { return matchError(m.queue().FailBatch(ctx, tickets)) }))
	} else {
		update = mutate(func() error { return m.queue().DelayBatch(ctx, first.Batch) })
	}
	if update != nil || first.Data.RoomPlan == nil {
		return errors.Join(cause, update)
	}
	return &matchPolicyError{first.Data.Request.Mode, "room-plan", cause}
}

func (m *Matchmaker) activeTicket(ctx context.Context, account string, clearReleased bool) (*matchmaking.Ticket, int, error) {
	ticket, slot, err := m.queue().TicketFor(ctx, account)
	if ticket == nil || err != nil || ticket.State != "matched" {
		return ticket, slot, err
	}
	if slot >= len(ticket.Data.Grants) {
		return nil, 0, ErrInvalid
	}
	grant := ticket.Data.Grants[slot]
	var held bool
	if m.rooms.directory != nil {
		held, err = m.rooms.directory.seats().Contains(ctx, grant.Room.ID, grant.Character)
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
		err = m.queue().DropMember(ctx, account, ticket.ID)
	}
	return nil, 0, err
}

func (m *Matchmaker) Current(ctx context.Context, account string) (matchmaking.Status, error) {
	ticket, slot, err := m.activeTicket(ctx, account, false)
	if err != nil {
		return matchmaking.Status{}, err
	}
	if ticket == nil {
		return matchmaking.Status{State: "idle"}, nil
	}
	return ticket.Status(slot), nil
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
	started := time.Now()
	var removedMode string
	err := m.coordinate(ctx, 1, func() error {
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
			if ticket.ConfirmationOpen {
				removedMode = ticket.Data.Request.Mode
				return m.queue().ResolveConfirmation(ctx, ticket.Batch, ticket.ID, account, true)
			}
			if err := m.queue().ResolveConfirmation(ctx, ticket.Batch, "", "", false); err != nil {
				return err
			}
			ticket, _, err = m.activeTicket(ctx, account, true)
			if err != nil || ticket == nil {
				return err
			}
		}
		removedMode = ticket.Data.Request.Mode
		return m.queue().Delete(ctx, ticket)
	})
	if err == nil && removedMode != "" {
		m.queueStats.observeCancel(removedMode, time.Since(started))
	}
	return err
}

func (m *Matchmaker) withEditableParty(ctx context.Context, id string, edit func() error) error {
	return m.coordinate(ctx, 1, func() error {
		if err := m.queue().Prune(ctx); err != nil {
			return err
		}
		inFlight, err := m.queue().PartyInFlight(ctx, id)
		if err != nil {
			return err
		}
		if inFlight {
			return netcode.ErrRoomBusy
		}
		return edit()
	})
}
