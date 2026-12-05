package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

const (
	maxRoomsPerAccount = 4
	roomIdleTimeout    = 5 * time.Minute
	matchIdleTimeout   = time.Minute
)

type PlayerRoomEntry uint8

const (
	DirectPlayerRoom PlayerRoomEntry = iota
	WorldPlayerRoom
	ActivityPlayerRoom
)

type Mode struct {
	Key               string
	Name              string
	Labels            []string
	NumericProperties []string
	StringProperties  map[string][]string
	Ranked            bool
	Options           netcode.RoomOptions
	// Parent designates a linked child mode which cannot be entered directly.
	Parent string
	// PublicMap is optional client-facing metadata included verbatim in admission grants.
	PublicMap       json.RawMessage
	MatchLevel      func(Character) int
	Matchmaking     MatchPolicy
	PlayerEntry     PlayerRoomEntry
	ActivityPlayers int
	// FixedActivitySeats sizes each instance to its authorized entry group.
	FixedActivitySeats bool
	// ActivityOpen governs new allocations and pending public matchmaking.
	ActivityOpen func(time.Time) bool
	// ActivityLoadTimeout bounds the first admission and loading window.
	ActivityLoadTimeout time.Duration
	// OnVoluntaryLeave handles a player's authenticated exit from this mode.
	// Transport loss, reconnect expiry and administrative removal use seat lifecycle rules.
	OnVoluntaryLeave    func(context.Context, string, Identity, string) error
	ValidateMatchMember func(context.Context, Character) error
	// AuthorizeMatchProposal checks the selected accounts in the transaction
	// that transitions their queued tickets into preparation.
	AuthorizeMatchProposal func(context.Context, *sql.Tx, []string) error
	// ConfirmMatchMember resolves game admission data to save with the confirmation.
	ConfirmMatchMember func(context.Context, *sql.Tx, string, json.RawMessage) (json.RawMessage, error)
	// BeforeReserve prepares an activity's trusted departure. Its completion
	// callback runs with the destination's durable seat claim.
	BeforeReserve func(context.Context, roomdirectory.RoomView, []admission.Member, string) (admission.ReservationPreparation, error)
	// PreferFilledRooms ranks available public quick-join rooms by held seats.
	PreferFilledRooms bool
	AdmissionData     func(Character) ([]byte, error)
	// PrepareAdmission applies game policy to the computed actor data before
	// a new seat or linked passage receives its ticket. The batch is set when
	// assigning a match with game-specific confirmation data.
	PrepareAdmission func(ctx context.Context, view roomdirectory.RoomView, character Character, data []byte, matchBatch string, prepared json.RawMessage) ([]byte, error)
	// HideRoomMember is a trusted admission policy. A hidden seat still
	// participates in gameplay but other players do not see it in the roster.
	HideRoomMember func(Character) bool
	// Persistent creates or reopens one saved world per owner and mode.
	// The world factory receives saved data instead of the configured defaults.
	Persistent bool
	// PersonalWorld permits explicitly opening a private, durable world for this map family.
	PersonalWorld bool
	// ProvisionedPersonalWorld requires the application to create the saved
	// world before issuing an admission or creating a runtime room for it.
	ProvisionedPersonalWorld bool
	// TemporaryPersonalWorld allows the host to clean up retired worlds of this mode.
	TemporaryPersonalWorld bool
	// RequireOnlineOwnerForVisitors makes current game presence a visit condition.
	RequireOnlineOwnerForVisitors bool
	// IndependentVisitPolicy gives this linked map its own visit permissions.
	IndependentVisitPolicy bool
	// KeepWhileWorldOccupied retains a saved map's live state while a sibling is occupied.
	KeepWhileWorldOccupied bool
	PreparePersonalRoom    func(context.Context, PersonalRoom, netcode.RoomOptions) (netcode.RoomOptions, error)
	// LoadPersonalRoomStart reads committed first-tick data for a fresh
	// personal instance after the previous room's ordered results settled.
	LoadPersonalRoomStart func(context.Context, *sql.Tx, string, uint32) ([]byte, error)
	// ProjectWorldState produces the committed snapshot needed by this room mode.
	// Its reads must be bounded by the supplied revision.
	ProjectWorldState func(context.Context, worlds.StateReader, worlds.Snapshot) ([]byte, error)
	// PendingRoomResults reports locally accepted persistent effects of this
	// room. Closing retains their authority after removing the live route.
	PendingRoomResults func(string) (pending bool, ordered []netcode.Tick)
	PersonalAdmission  func(Character, *PersonalPosition) ([]byte, error)
	// RecoverPersonalLanding selects the position and map after a world has
	// lost its previous room. A blank map keeps the platform's default landing.
	RecoverPersonalLanding func(ctx context.Context, world, owner, account string) (string, *PersonalPosition, error)
	// Checkpoint returns the updated save, or nil when nothing changed.
	Checkpoint func(Character, netcode.ActorState) (json.RawMessage, error)
	// SaveActor runs within the held seat's checkpoint transaction. The flag
	// indicates the seat is being released, including after reconnect expiry.
	SaveActor func(context.Context, *sql.Tx, roomdirectory.RoomView, Character, netcode.ActorState, bool) error
	// RetireWhenEmpty releases an instance as soon as its last seat or held
	// reconnect slot ends. Unoccupied rooms waiting for their first ticket keep
	// the usual idle grace.
	RetireWhenEmpty func(roomdirectory.CreateRoom) bool
	// ReconnectRetention selects a trusted policy from the authoritative
	// character at admission. Nil uses the mode's default reconnect grace.
	ReconnectRetention func(Character) netcode.ReconnectRetention
}

// CloneDefinition copies a mode's mutable declarations for a new owner.
func (m Mode) CloneDefinition() Mode {
	m.Labels = slices.Clone(m.Labels)
	m.NumericProperties = slices.Clone(m.NumericProperties)
	m.StringProperties = cloneMatchStringProperties(m.StringProperties)
	m.PublicMap = slices.Clone(m.PublicMap)
	m.Matchmaking.WaitStages = cloneMatchWaitStages(m.Matchmaking.WaitStages)
	m.Options = m.Options.CloneDefinition()
	return m
}

type ModeView = roomdirectory.ModeView

func (m Mode) visitScope() string {
	if m.IndependentVisitPolicy {
		return m.Key
	}
	return ""
}

type roomInstance struct {
	control       *roomControlGate
	room          *netcode.Room
	definition    roomdirectory.CreateRoom
	createRequest roomdirectory.CreateRoom
	owner         string
	requestID     string
	matchRoom     bool
	parentRoom    string
	worldID       string
	idleSince     time.Time
	used          bool
}

type placement struct {
	visitSuspended       bool // the seat is in a temporary activity outside its saved map
	room                 *netcode.Room
	account              string
	personalWorld        string
	visitMap             string
	access               admission.AccessState
	takeoverResumeHash   [32]byte
	takeoverTicket       bool
	progress             *characterProgress
	passage              *passageReceipt
	reconnectReleaseTick netcode.Tick
}

type characterProgress struct {
	character Character
	actor     *netcode.ActorCheckpoint
	capture   func(Character, netcode.ActorState) (json.RawMessage, error)
	save      func(context.Context, *sql.Tx, roomdirectory.RoomView, Character, netcode.ActorState, bool) error
	view      roomdirectory.RoomView
	nextSave  time.Time
	worldID   string
	modeKey   string
}

type Rooms struct {
	network     *netcode.Server
	node        roomdirectory.Node
	modes       map[string]Mode
	store       *Store
	events      *PlatformEvents
	directory   *roomDirectory
	chatWatches roomChatWatches

	analyticsFailures atomic.Uint64
	directoryMetrics  roomDirectoryMetrics

	personalMapMu sync.RWMutex
	personalMaps  map[string]map[*netcode.Room]struct{}

	mu             sync.RWMutex
	items          map[string]roomInstance
	draining       bool
	creatingParent string // Guarded by mu. Only one construction runs at a time.
	creatingOwner  string
	createMu       sync.Mutex
	joinMu         sync.Mutex

	// Normal seat transitions share this barrier and lock their characters.
	// Exclusive access is reserved for host-wide recovery and shutdown work.
	admitMu                sync.RWMutex
	characterTransitions   characterTransitions
	placementMu            sync.RWMutex
	placements             map[string]placement
	pendingAdmissions      map[string]string // Character to account, before access checks finish.
	bans                   map[string]time.Time
	roomAccessMu           sync.Mutex
	roomAccessReady        bool
	roomAccessAfter        int64
	reapMu                 sync.Mutex
	checkpointCaptureAfter string // Owned by the checkpoint maintenance lane.
	checkpointRestoreAfter string // Owned by the transfer maintenance lane.
}

func NewRooms(network *netcode.Server, node roomdirectory.Node, modes []Mode) (*Rooms, error) {
	if node.Role == "" {
		node.Role = roomdirectory.NodeCombined
	}
	hosting := node.Role.AllowsRooms()
	if !node.Role.Valid() || !ValidKey(node.ID, 64) || !validOrigin(node.API) || len(modes) == 0 ||
		hosting != (network != nil) || hosting != (node.UDP != "") || !hosting && (node.DirectIP || node.UDPIdentity != "") {
		return nil, ErrInvalid
	}
	if node.UDPIdentity != "" && (node.DirectIP || node.UDPIdentity != UDPHostIdentity(node.ID) || !validHostOrigin(node.API)) {
		return nil, ErrInvalid
	}
	rooms := &Rooms{
		network: network, node: node, modes: make(map[string]Mode, len(modes)),
		personalMaps: make(map[string]map[*netcode.Room]struct{}),
		items:        make(map[string]roomInstance), placements: make(map[string]placement), bans: make(map[string]time.Time),
	}
	for _, mode := range modes {
		if _, duplicate := rooms.modes[mode.Key]; duplicate || !ValidKey(mode.Key, 64) || hosting && mode.Options.NewWorld == nil {
			return nil, ErrInvalid
		}
		if mode.Persistent && (mode.Parent != "" || !validSave(mode.Options.Initial)) ||
			len(mode.PublicMap) > 0 && !json.Valid(mode.PublicMap) || mode.FixedActivitySeats && !mode.acceptsLinkedActivity() {
			return nil, ErrInvalid
		}
		if mode.PersonalWorld && (mode.Persistent || mode.PersonalAdmission == nil || mode.Options.Recovery != nil && mode.Parent != "") {
			return nil, ErrInvalid
		}
		if !validLabelKeys(mode.Labels) || !validLabelKeys(mode.NumericProperties) {
			return nil, ErrInvalid
		}
		if err := ValidateMatchStringProperties(mode.StringProperties); err != nil {
			return nil, err
		}
		if confirm := mode.Matchmaking.ConfirmationTimeout; confirm != 0 && (confirm < time.Second || confirm > 2*time.Minute) {
			return nil, ErrInvalid
		}
		if err := ValidateMatchWaitStages(mode.Matchmaking.WaitStages, mode.Options.Config.MaxPlayers); err != nil {
			return nil, err
		}
		rooms.modes[mode.Key] = mode.CloneDefinition()
	}
	for _, mode := range rooms.modes {
		if mode.Parent != "" {
			parent, exists := rooms.modes[mode.Parent]
			if !exists || parent.Parent != "" || !validName(strings.TrimSpace(mode.Name)) {
				return nil, ErrInvalid
			}
		}
	}
	return rooms, nil
}

// ConfigurePersistence attaches durable room access and world state before
// the host starts accepting work. A program can use it without mounting NewAPI.
func (r *Rooms) ConfigurePersistence(store *Store) error {
	if store == nil || (r.store != nil && r.store != store) ||
		(r.directory != nil && r.directory.store != store) {
		return ErrInvalid
	}
	r.store = store
	return nil
}

func (r *Rooms) localRoom(id string) (*netcode.Room, bool) {
	if r.network == nil {
		return nil, false
	}
	return r.network.Room(id)
}

func (r *Rooms) peerCount() int {
	if r.network == nil {
		return 0
	}
	return r.network.PeerCount()
}

func (r *Rooms) Modes() []ModeView {
	result := make([]ModeView, 0, len(r.modes))
	for _, key := range slices.Sorted(maps.Keys(r.modes)) {
		mode := r.modes[key]
		view := ModeView{Key: key, Capacity: mode.Options.Config.MaxPlayers, Name: mode.Name, Labels: slices.Clone(mode.Labels),
			Ranked: mode.Ranked, PersonalWorld: mode.PersonalWorld}
		view.NumericProperties = slices.Clone(mode.NumericProperties)
		view.StringProperties = cloneMatchStringProperties(mode.StringProperties)
		if mode.Parent != "" {
			continue
		}
		result = append(result, view)
	}
	return result
}

func (r *Rooms) Create(ctx context.Context, owner string, request roomdirectory.CreateRoom, requestID string) (roomdirectory.RoomView, error) {
	return r.allocate(ctx, owner, request, requestID, false)
}

func (r *Rooms) create(ctx context.Context, owner string, request roomdirectory.CreateRoom, requestID string, matchRoom bool) (roomdirectory.RoomView, error) {
	return r.createRoom(ctx, owner, request, requestID, matchRoom, "", "", activityAllocation{})
}

func (r *Rooms) createRoom(ctx context.Context, owner string, request roomdirectory.CreateRoom, requestID string, matchRoom bool,
	parent, joinFilterKey string, activity activityAllocation) (roomdirectory.RoomView, error) {
	if r.network == nil {
		return roomdirectory.RoomView{}, netcode.ErrRoomLocked
	}
	request.Name = strings.TrimSpace(request.Name)
	mode, exists := r.modes[request.Mode]
	if !exists || !validName(request.Name) || !mode.validLabels(request.Labels) || requestID != "" && !ValidKey(requestID, 96) ||
		!mode.allowsActivitySeats(request, activity.seats) {
		return roomdirectory.RoomView{}, ErrInvalid
	}
	request.Labels = maps.Clone(request.Labels)
	if parent == "" && mode.Parent != "" {
		return roomdirectory.RoomView{}, ErrForbidden
	}
	if mode.Persistent && (matchRoom || parent != "") {
		return roomdirectory.RoomView{}, ErrForbidden
	}
	if request.Personal && (!mode.PersonalWorld || !request.Unlisted || matchRoom) {
		return roomdirectory.RoomView{}, ErrForbidden
	}
	if joinFilterKey != "" && (r.directory == nil || request.Unlisted || parent != "" || matchRoom || mode.Persistent ||
		joinFilterKey != (JoinRoomFilter{Mode: request.Mode, Labels: request.Labels}).Key()) {
		return roomdirectory.RoomView{}, ErrInvalid
	}
	r.createMu.Lock()
	defer r.createMu.Unlock()
	if err := ctx.Err(); err != nil {
		return roomdirectory.RoomView{}, err
	}
	creation, err := r.inspectRoomCreation(owner, &request, requestID, parent, mode)
	if err != nil {
		return roomdirectory.RoomView{}, err
	}
	if creation.existing.ID == "" {
		defer r.finishRoomCreation()
	}
	if r.store != nil && r.directory == nil {
		if err := r.store.requireRoomAccount(ctx, owner); err != nil {
			return roomdirectory.RoomView{}, err
		}
	}
	if creation.existing.ID != "" {
		return creation.existing, nil
	}
	savedMode := mode.Persistent || request.Personal && parent == ""
	if r.directory != nil && requestID != "" {
		if prior, err := r.previousRoom(ctx, owner, requestID, request); !errors.Is(err, ErrNotFound) {
			return prior, err
		}
	}
	if savedMode && r.directory != nil {
		if prior, err := r.activeWorld(ctx, owner, request); !errors.Is(err, ErrNotFound) {
			return prior, err
		}
	}
	if err := r.checkModeAdmission(ctx, mode.Key); err != nil {
		return roomdirectory.RoomView{}, err
	}
	now := time.Now()
	confirmedAt := activity.confirmedAt
	if confirmedAt.IsZero() {
		confirmedAt = now
	}
	if !mode.activityOpenAt(confirmedAt) {
		return roomdirectory.RoomView{}, ErrActivityClosed
	}
	if parent == "" && creation.ownerRooms >= maxRoomsPerAccount {
		return roomdirectory.RoomView{}, netcode.ErrRoomBusy
	}
	if creation.totalRooms >= r.network.MaxRooms() {
		return roomdirectory.RoomView{}, netcode.ErrRoomBusy
	}
	if r.directory != nil && parent == "" && r.network.PeerCount() >= r.network.Limits().MaxConnections {
		return roomdirectory.RoomView{}, netcode.ErrRoomBusy
	}
	options := r.roomOptions(mode)
	if activity.seats != 0 {
		options.Config.MaxPlayers = activity.seats
	}
	if mode.ActivityLoadTimeout != 0 {
		options.EntryDeadline = activity.reserveUntil
		if options.EntryDeadline.IsZero() {
			options.EntryDeadline = now.Add(mode.ActivityLoadTimeout)
		}
	} else if !activity.reserveUntil.IsZero() {
		options.ReservationDeadline = activity.reserveUntil
	}
	if parent != "" || mode.PersonalWorld && !request.Personal {
		options.Recovery = nil
	}
	var saved worlds.Snapshot
	var initialWorldData []byte
	deferredStart := request.Personal && mode.LoadPersonalRoomStart != nil
	loadWorldStart := func(tx *sql.Tx) (err error) {
		if deferredStart {
			initialWorldData, err = mode.LoadPersonalRoomStart(ctx, tx, saved.ID, options.Config.TicksPerSecond)
		}
		return err
	}
	roomID := rand.Text()
	if mode.Persistent {
		if r.store == nil {
			return roomdirectory.RoomView{}, ErrInvalid
		}
		saved, err = r.store.openWorld(ctx, owner, mode.Key, options.Initial)
		if err != nil {
			return roomdirectory.RoomView{}, err
		}
		options.Initial = saved.Data
	} else if request.Personal {
		if r.store == nil {
			return roomdirectory.RoomView{}, ErrInvalid
		}
		if creation.parentWorld != "" {
			saved, err = r.store.world(ctx, creation.parentWorld)
		} else {
			saved, err = r.openPersonalWorld(ctx, owner, mode)
		}
		if err != nil {
			return roomdirectory.RoomView{}, err
		}
		if r.directory == nil {
			if _, err := InTx(ctx, r.store, func(tx *sql.Tx) (struct{}, error) {
				if err := resolveRetiredResults(ctx, tx, saved.ID, mode.Key); err != nil {
					return struct{}{}, err
				}
				return struct{}{}, loadWorldStart(tx)
			}); err != nil {
				return roomdirectory.RoomView{}, err
			}
			// A retired critical result may have committed after the first read.
			saved, err = r.store.world(ctx, saved.ID)
			if err != nil {
				return roomdirectory.RoomView{}, err
			}
		}
		options, err = r.preparePersonalWorldOptions(ctx, mode, options, saved.ID, roomID)
		if err != nil {
			return roomdirectory.RoomView{}, err
		}
	}
	options.DeferWorldStart = deferredStart
	room, err := r.network.AddRoom(roomID, options)
	if err != nil {
		return roomdirectory.RoomView{}, err
	}
	if request.Personal {
		if err := offerWorldState(ctx, r.store.db, room, mode, saved); err != nil {
			r.network.RemoveRoom(room.Name())
			return roomdirectory.RoomView{}, err
		}
	}
	item := roomInstance{control: newRoomControlGate(), room: room, definition: request, createRequest: request, owner: owner, requestID: requestID,
		matchRoom: matchRoom, parentRoom: parent, worldID: saved.ID, idleSince: time.Now()}
	view, err := r.createdRoomView(item, false)
	if err != nil {
		r.stopUnpublishedRoom(item, false)
		return roomdirectory.RoomView{}, err
	}
	if r.directory != nil {
		cleanup, err := r.directory.publishCreation(ctx, view, requestID, joinFilterKey, matchRoom, func(tx *sql.Tx) error {
			if err := prepareRoomPublication(ctx, tx, room, mode, saved); err != nil {
				return err
			}
			return loadWorldStart(tx)
		})
		if err != nil {
			r.stopUnpublishedRoom(item, cleanup)
			if requestID != "" && (errors.Is(err, ErrConflict) || errors.Is(err, netcode.ErrRoomBusy)) {
				if prior, lookupErr := r.previousRoom(ctx, owner, requestID, request); !errors.Is(lookupErr, ErrNotFound) {
					return prior, lookupErr
				}
			}
			if savedMode && errors.Is(err, ErrConflict) {
				return r.activeWorld(ctx, owner, request)
			}
			return roomdirectory.RoomView{}, err
		}
	}
	if deferredStart {
		err = room.StartWorld(initialWorldData)
	}
	if err == nil {
		view, err = r.createdRoomView(item, true)
	}
	if err != nil {
		r.stopUnpublishedRoom(item, r.directory != nil)
		if r.directory != nil {
			work, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			err = errors.Join(err, r.directory.remove(work, room.Name()))
		}
		return roomdirectory.RoomView{}, err
	}
	if r.directory == nil && r.store != nil {
		r.recordLocalRoomAnalytics(ctx, item, roomCreatedAnalytics)
	}
	return view, nil
}

func (r *Rooms) roomOptions(mode Mode) netcode.RoomOptions {
	options := mode.Options
	if r.events != nil && r.events.queue != nil {
		options.ObserveSeats = r.events.observeRoomSeats(r.node.ID, mode.Key, options.ObserveSeats)
	}
	if r.directory == nil {
		options.Recovery = nil
		return options
	}
	active := options.Active
	options.Active = func() bool { return r.LeaseActive() && (active == nil || active()) }
	if options.Recovery != nil {
		recovery := *options.Recovery
		recovery.Authority = r.directory.incarnation
		options.Recovery = &recovery
	}
	return options
}

func (r *Rooms) activeWorld(ctx context.Context, owner string, request roomdirectory.CreateRoom) (roomdirectory.RoomView, error) {
	prior, err := r.directory.projection().ActiveWorld(ctx, owner, request.Mode)
	if errors.Is(err, roomdirectory.ErrNotFound) && request.Personal {
		recovering, lookup := r.directory.projection().RecoveringWorld(ctx, owner, request.Mode)
		if lookup != nil {
			return roomdirectory.RoomView{}, lookup
		}
		if recovering {
			return roomdirectory.RoomView{}, errPersonalWorldRecovering
		}
	}
	if err != nil {
		return roomdirectory.RoomView{}, directoryError(err)
	}
	if prior.Node.ID == r.node.ID {
		if _, err := r.Get(prior.ID); err != nil {
			return roomdirectory.RoomView{}, roomdirectory.ErrUnavailable
		}
	}
	return reopenWorld(prior, request)
}

func reopenWorld(prior roomdirectory.RoomView, request roomdirectory.CreateRoom) (roomdirectory.RoomView, error) {
	if prior.Unlisted != request.Unlisted || prior.Personal != request.Personal {
		return roomdirectory.RoomView{}, ErrConflict
	}
	return prior, nil
}

func (r *Rooms) previousRoom(ctx context.Context, owner, requestID string, request roomdirectory.CreateRoom) (roomdirectory.RoomView, error) {
	view, err := r.directory.projection().ByRequest(ctx, owner, requestID, request)
	if err == nil && view.Node.ID == r.node.ID {
		if _, err := r.Get(view.ID); err != nil {
			return roomdirectory.RoomView{}, roomdirectory.ErrUnavailable
		}
	}
	return view, directoryError(err)
}

func (r *Rooms) List(viewer, mode string, all bool) []roomdirectory.RoomView {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]roomdirectory.RoomView, 0, len(r.items))
	for _, key := range slices.Sorted(maps.Keys(r.items)) {
		item := r.items[key]
		if !all && (item.room.Closed() || item.parentRoom != "" || item.definition.Unlisted && (viewer == "" || item.owner != viewer)) ||
			mode != "" && item.definition.Mode != mode {
			continue
		}
		result = append(result, r.view(item))
	}
	return result
}

func (r *Rooms) Get(id string) (roomdirectory.RoomView, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	item, found := r.items[id]
	if !found || item.room.Closed() {
		return roomdirectory.RoomView{}, ErrNotFound
	}
	return r.view(item), nil
}

func (r *Rooms) lookup(ctx context.Context, id string) (roomdirectory.RoomView, error) {
	if r.directory == nil {
		return r.Get(id)
	}
	view, err := r.directory.room(ctx, id)
	if err == nil && view.Node.ID == r.node.ID {
		return r.withLocalOccupancy(view)
	}
	return view, err
}

func (r *Rooms) browse(ctx context.Context, viewer, mode string) ([]roomdirectory.RoomView, error) {
	if r.directory == nil {
		return r.List(viewer, mode, false), nil
	}
	views, err := r.directory.list(ctx, viewer, mode)
	if err != nil {
		return nil, err
	}
	rooms := views[:0]
	for _, view := range views {
		if view.Node.ID == r.node.ID {
			view, err = r.withLocalOccupancy(view)
			if err != nil {
				continue
			}
		}
		rooms = append(rooms, view)
	}
	return rooms, nil
}

func (r *Rooms) withLocalOccupancy(view roomdirectory.RoomView) (roomdirectory.RoomView, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	item, found := r.items[view.ID]
	if !found || item.room.Closed() {
		return roomdirectory.RoomView{}, ErrNotFound
	}
	// Keep the discovery data from the same SQL snapshot as the filter.
	live := item.room.Occupancy()
	view.Connected, view.Reconnecting, view.Reserved = live.Connected, live.Reconnecting, live.Reserved
	// Keep capacity, visibility and the reservation policy on the same
	// committed directory snapshot while a new policy is installed locally.
	view.Accepting = view.Accepting && !r.draining && r.LeaseActive()
	return view, nil
}

func (r *Rooms) Draining() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.draining || !r.LeaseActive()
}

func (r *Rooms) view(item roomInstance) roomdirectory.RoomView {
	definition := item.definition
	definition.Labels = maps.Clone(definition.Labels)
	view := r.withOccupancy(roomdirectory.RoomView{
		ID: item.room.Name(), CreateRoom: definition, Owner: item.owner, ParentRoom: item.parentRoom, WorldID: item.worldID, Node: r.node,
	}, item.room)
	if install := item.control.pending.Load(); install != nil {
		view.Capacity = install.previous.Capacity
		view.ReservationSeconds = install.previous.ReservationSeconds
		view.Accepting = install.previous.Accepting && !r.draining && r.LeaseActive()
	}
	return view
}

func (r *Rooms) withOccupancy(view roomdirectory.RoomView, room *netcode.Room) roomdirectory.RoomView {
	occupancy := room.Occupancy()
	view.Capacity, view.Connected, view.Reserved = occupancy.Capacity, occupancy.Connected, occupancy.Reserved
	view.Reconnecting = occupancy.Reconnecting
	view.Accepting = occupancy.Accepting && !r.draining && r.LeaseActive()
	view.ReservationSeconds = int(occupancy.ReservationTTL / time.Second)
	return view
}

func (r *Rooms) Reserve(ctx context.Context, roomID string, characters []Character) ([]admission.Grant, error) {
	return r.reserve(ctx, roomID, characters, nil)
}

func (r *Rooms) reserve(ctx context.Context, roomID string, characters []Character, filter *JoinRoomFilter) ([]admission.Grant, error) {
	return r.reservePersonal(ctx, roomID, characters, filter, nil)
}

func (r *Rooms) reservePersonal(ctx context.Context, roomID string, characters []Character, filter *JoinRoomFilter,
	personal *personalReservation) (_ []admission.Grant, err error) {
	started := time.Now()
	defer func() { r.directoryMetrics.observePhase(seatIssuePhase, started, err) }()
	release, err := r.lockRoomControl(ctx, roomID)
	if err != nil {
		return nil, err
	}
	defer release()
	r.mu.RLock()
	item, found := r.items[roomID]
	draining := r.draining || !r.LeaseActive()
	r.mu.RUnlock()
	if !found || filter != nil && !filter.MatchesListing(item.definition, item.parentRoom) {
		return nil, ErrNotFound
	}
	if item.parentRoom != "" && (!item.definition.Personal || personal == nil) {
		return nil, ErrForbidden
	}
	if draining {
		return nil, netcode.ErrRoomLocked
	}
	mode := r.modes[item.definition.Mode]
	if len(characters) == 0 || len(characters) > mode.Options.Config.MaxPlayers {
		return nil, netcode.ErrInvalidAdmission
	}
	var preparation admission.ReservationPreparation
	var preparationCompleted bool
	if mode.BeforeReserve != nil {
		preparation, err = mode.BeforeReserve(ctx, r.view(item), admissionMembers(characters), characters[0].matchBatch)
		if preparation.Release != nil {
			defer func() {
				if !preparationCompleted {
					preparation.Release()
				}
			}()
		}
		if err != nil {
			return nil, err
		}
		if preparation.Complete != nil && r.store == nil {
			return nil, ErrInvalid
		}
	}
	ids := make([]string, len(characters))
	for index, character := range characters {
		ids[index] = character.ID
	}
	releaseCharacters, err := r.lockCharacterTransitions(ctx, true, ids...)
	if err != nil {
		return nil, err
	}
	defer releaseCharacters()
	forgetAdmissions := r.trackAdmissions(characters)
	defer forgetAdmissions()
	var onlineOwner string
	if item.definition.Personal {
		if personal == nil || personal.WorldID != item.worldID || len(characters) != 1 || filter != nil ||
			characters[0].roomAccess == nil || !ValidKey(personal.Token, 64) {
			return nil, ErrForbidden
		}
		if characters[0].AccountID != item.owner && personal.MapKey != mode.visitScope() {
			return nil, ErrForbidden
		}
		if mode.RequireOnlineOwnerForVisitors && characters[0].AccountID != item.owner {
			var err error
			switch {
			case personal.RecoverFrom != "" || personal.Continued:
				err = admission.RequireOwnerForContinuingVisit(ctx, r.store.db, personal.WorldID, item.owner)
			default:
				onlineOwner = item.owner
				err = admission.RequireOnlineOwner(ctx, r.store.db, onlineOwner)
			}
			if err != nil {
				return nil, err
			}
		}
		if err := r.store.validatePersonalReservation(ctx, *personal, characters[0]); err != nil {
			return nil, err
		}
		if err := r.checkPersonalCapacity(item, characters[0].ID); err != nil {
			return nil, err
		}
	} else if personal != nil {
		return nil, ErrForbidden
	}
	if r.store != nil && r.directory == nil {
		if err := r.store.requireRoomAccount(ctx, item.owner); err != nil {
			return nil, err
		}
	}
	access := make([]admission.AccessState, len(characters))
	var members []admission.Member
	if r.store != nil || r.directory != nil {
		members = admissionMembers(characters)
	}
	if r.store != nil {
		if err := r.initializeRoomAccess(ctx); err != nil {
			return nil, err
		}
		var err error
		access, err = admission.NewSeats(r.store.db).CheckAccess(ctx, members)
		if err != nil {
			return nil, seatError(err)
		}
	}
	allHeld := true
	distinct := make(map[string]bool, len(characters))
	for index, character := range characters {
		if distinct[character.ID] {
			return nil, netcode.ErrInvalidAdmission
		}
		distinct[character.ID] = true
		if time.Now().Before(r.bans[character.AccountID]) {
			return nil, ErrForbidden
		}
		if r.store != nil && r.directory == nil && character.AccountID != item.owner {
			if err := r.store.requireRoomAccount(ctx, character.AccountID); err != nil {
				return nil, err
			}
		}
		if placed := r.placementOf(character.ID); placed.room != nil {
			if placed.passage != nil && !placed.passage.committed {
				return nil, netcode.ErrRoomBusy
			}
			previous := placed.room
			if placed.access.Generation != access[index].Generation {
				if err := r.revokePlacement(ctx, character.ID, placed); err != nil {
					return nil, err
				}
				allHeld = false
				continue
			}
			members := previous.Members()
			held := slices.IndexFunc(members, func(m netcode.RoomMember) bool { return m.Principal == character.ID })
			if held >= 0 {
				if previous != item.room {
					return nil, ErrConflict
				}
				if members[held].State == netcode.MemberReserved &&
					!admission.AllowsSession(placed.access.Session, access[index].Session) {
					return nil, ErrForbidden
				}
				continue
			}
			if err := r.releaseSeat(ctx, previous.Name(), character.ID); err != nil {
				return nil, err
			}
		}
		allHeld = false
	}
	if err := r.checkModeAdmission(ctx, mode.Key); err != nil {
		if allHeld && errors.Is(err, admission.ErrPaused) {
			if err := r.store.requireRoomAccount(ctx, item.owner); err != nil {
				return nil, err
			}
			return r.replayModeReservations(ctx, item.room, mode, characters)
		}
		return nil, err
	}
	for index, character := range characters {
		if r.placementOf(character.ID).room == nil {
			placed := placement{room: item.room, account: character.AccountID, access: access[index]}
			if personal != nil {
				placed.personalWorld = personal.WorldID
				placed.visitMap = personal.MapKey
			}
			r.setPlacement(character.ID, placed)
		}
	}
	if r.directory != nil {
		if r.directory.recoveryModes[mode.Key] != "" || personal != nil {
			for i := range members {
				bound := r.placementOf(members[i].Character).access
				members[i].RoomAccess = &admission.AccessRef{Generation: &bound.Generation, Session: bound.Session}
			}
		}
		claimStarted := time.Now()
		err := seatError(r.directory.seats().ClaimPrepared(ctx, r.directory.seatAuthority(), roomID, members, preparation.Complete))
		r.directoryMetrics.observePhase(seatClaimPhase, claimStarted, err)
		if err != nil {
			r.releaseAbsent(ctx, item.room, characters)
			if allHeld && errors.Is(err, admission.ErrPaused) {
				return r.replayModeReservations(ctx, item.room, mode, characters)
			}
			return nil, err
		}
		preparationCompleted = true
	}
	admissions := make([]netcode.Admission, len(characters))
	r.mu.RLock()
	view := r.view(item)
	r.mu.RUnlock()
	for index, character := range characters {
		admission, err := r.admission(ctx, view, mode, character, personal)
		if err != nil {
			r.releaseAbsent(ctx, item.room, characters)
			return nil, err
		}
		admissions[index] = admission
	}
	ticketStarted := time.Now()
	reserved, err := item.room.ReserveSeats(ctx, admissions, 0)
	r.directoryMetrics.observePhase(seatTicketPhase, ticketStarted, err)
	if err != nil {
		r.releaseAbsent(ctx, item.room, characters)
		return nil, err
	}
	if r.directory == nil && preparation.Complete != nil {
		_, err := InTx(ctx, r.store, func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, preparation.Complete(ctx, tx)
		})
		if err != nil {
			work, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			for _, character := range characters {
				_ = item.room.Leave(work, character.ID)
			}
			r.releaseAbsent(work, item.room, characters)
			return nil, err
		}
		preparationCompleted = true
	}
	if personal != nil {
		if err := r.recordPersonalReservation(ctx, roomID, *personal, characters[0], onlineOwner); err != nil {
			if !allHeld || errors.Is(err, ErrForbidden) || errors.Is(err, admission.ErrWorldOwnerOffline) {
				work, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
				defer cancel()
				_ = item.room.Leave(work, characters[0].ID)
				r.releaseAbsent(work, item.room, characters)
			}
			return nil, err
		}
	}
	r.mu.Lock()
	if current, ok := r.items[roomID]; ok && current.room == item.room {
		current.used = true
		r.items[roomID] = current
	}
	r.mu.Unlock()
	return r.reservationGrants(item.room.Name(), mode, characters, reserved), nil
}

func (r *Rooms) replayModeReservations(ctx context.Context, room *netcode.Room, mode Mode, characters []Character) ([]admission.Grant, error) {
	ids := make([]string, len(characters))
	for i, character := range characters {
		ids[i] = character.ID
	}
	started := time.Now()
	reserved, err := room.ReplayReservations(ctx, ids)
	r.directoryMetrics.observePhase(seatTicketPhase, started, err)
	if errors.Is(err, netcode.ErrRoomLocked) || errors.Is(err, netcode.ErrIdentityInUse) {
		return nil, admission.ErrPaused
	}
	if err != nil {
		return nil, err
	}
	return r.reservationGrants(room.Name(), mode, characters, reserved), nil
}

func (r *Rooms) reservationGrants(roomID string, mode Mode, characters []Character, reserved []netcode.SeatReservation) []admission.Grant {
	r.mu.RLock()
	view := r.view(r.items[roomID])
	r.mu.RUnlock()
	grants := make([]admission.Grant, len(reserved))
	for index, seat := range reserved {
		grants[index] = r.reservationGrant(view, mode, characters[index].ID, seat)
	}
	return grants
}

func (r *Rooms) reservationGrant(view roomdirectory.RoomView, mode Mode, character string, seat netcode.SeatReservation) admission.Grant {
	return admission.Grant{Room: view, Character: character, Ticket: base64.RawURLEncoding.EncodeToString(seat.Ticket[:]), ExpiresAt: seat.ExpiresAt,
		Map: slices.Clone(mode.PublicMap), AuthorityGeneration: r.recoveryGeneration(view)}
}

func (r *Rooms) admission(ctx context.Context, view roomdirectory.RoomView, mode Mode, character Character, personal *personalReservation) (netcode.Admission, error) {
	admission := netcode.Admission{Principal: character.ID}
	matchBatch := character.matchBatch
	prepared := character.prepared
	if mode.Checkpoint != nil || mode.SaveActor != nil {
		placed := r.placementOf(character.ID)
		if placed.progress == nil {
			if r.store == nil {
				return netcode.Admission{}, ErrInvalid
			}
			// Read after claiming the character. An earlier request may have
			// read a revision while another host was saving its departing seat.
			latest, err := r.store.Character(ctx, character.AccountID, character.ID)
			if err != nil {
				return netcode.Admission{}, err
			}
			placed.progress = &characterProgress{character: latest, actor: new(netcode.ActorCheckpoint),
				capture: mode.Checkpoint, save: mode.SaveActor, view: view}
			if personal != nil {
				placed.progress.worldID, placed.progress.modeKey = personal.WorldID, mode.Key
			}
			r.setPlacement(character.ID, placed)
		}
		character = placed.progress.character
		admission.Checkpoint = placed.progress.actor
	}
	var err error
	if personal == nil {
		admission.ActorData, err = mode.actorData(character)
	} else {
		point := personal.Position
		if point == nil && personal.RecoverFrom == "" {
			point, err = r.store.personalPosition(ctx, personal.WorldID, mode.Key, character.ID)
		}
		if err == nil {
			admission.ActorData, err = mode.PersonalAdmission(character, point)
		}
	}
	if err == nil && mode.PrepareAdmission != nil {
		admission.ActorData, err = mode.PrepareAdmission(ctx, view, character, admission.ActorData, matchBatch, prepared)
	}
	admission.Reconnect = mode.reconnectRetention(character)
	admission.HideMembership = mode.HideRoomMember != nil && mode.HideRoomMember(character)
	return admission, err
}

func (r *Rooms) releaseSeat(ctx context.Context, roomID, character string) error {
	placed := r.placementOf(character)
	if placed.passage != nil && !placed.passage.committed && placed.room != placed.passage.target {
		if err := r.cancelPassage(ctx, character, placed); err != nil {
			return err
		}
		placed = r.placementOf(character)
	}
	if placed.progress != nil && r.LeaseActive() {
		if err := r.checkpoint(ctx, placed, true); err != nil {
			return err
		}
	}
	if r.directory != nil {
		if placed.passage != nil && !placed.passage.committed {
			intent := placed.passage.intent
			if err := r.directory.releaseSeat(ctx, intent.Source, character, intent.SourceCheckpointTick); err != nil {
				return err
			}
		}
		firstValidTick := uint64(placed.reconnectReleaseTick)
		if firstValidTick == 0 {
			firstValidTick = nextSeatCheckpointTick(placed.room)
		}
		if err := r.directory.releaseSeat(ctx, roomID, character, firstValidTick); err != nil {
			return err
		}
	} else if placed.personalWorld != "" {
		if _, err := r.store.db.ExecContext(ctx, `UPDATE personal_world_memberships SET token='',updated_at=statement_timestamp()
			WHERE character_id=$1 AND room_id=$2 AND temporary_visit`, character, roomID); err != nil {
			return err
		}
	}
	r.deletePlacement(character)
	return nil
}

func (r *Rooms) releaseAbsent(parent context.Context, room *netcode.Room, characters []Character) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), time.Second)
	defer cancel()
	members := room.Members()
	for _, character := range characters {
		if !slices.ContainsFunc(members, func(m netcode.RoomMember) bool { return m.Principal == character.ID }) {
			// The maintenance loop retries failed release calls.
			r.releaseSeat(ctx, room.Name(), character.ID)
		}
	}
}

func (m Mode) reconnectRetention(character Character) netcode.ReconnectRetention {
	if m.ReconnectRetention == nil {
		return netcode.ReconnectRetention{}
	}
	return m.ReconnectRetention(character)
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
	release, err := r.lockCharacterTransitions(ctx, true, characterID)
	if err != nil {
		return err
	}
	defer release()
	return r.leaveSeat(ctx, roomID, characterID, true)
}

func (r *Rooms) leaveSeat(ctx context.Context, roomID, characterID string, cancelPersonal bool) error {
	r.mu.RLock()
	item, found := r.items[roomID]
	r.mu.RUnlock()
	if !found {
		return ErrNotFound
	}
	if err := item.room.Leave(ctx, characterID); err != nil {
		return err
	}
	if item.definition.Personal && cancelPersonal {
		if _, err := r.store.db.ExecContext(ctx, `UPDATE personal_world_memberships SET token=''
			WHERE character_id=$1 AND world_id=$2 AND room_id=$3`, characterID, item.worldID, roomID); err != nil {
			return err
		}
	}
	if r.placementOf(characterID).room == item.room {
		return r.releaseSeat(ctx, roomID, characterID)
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
	if r.directory == nil {
		r.bans[account] = until
	}
	var failures []error
	for id, placement := range r.placementSnapshot() {
		if placement.account != account {
			continue
		}
		if err := placement.room.Leave(ctx, id); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
			failures = append(failures, err)
			continue
		}
		if err := r.releaseSeat(ctx, placement.room.Name(), id); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (r *Rooms) Close(ctx context.Context, roomID, requester string, manage bool) error {
	item, wait, err := r.beginRoomClose(ctx, roomID, requester, manage)
	if err != nil {
		return err
	}
	if wait {
		select {
		case <-item.room.Done():
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, ok := r.items[roomID]; !ok || current.room != item.room {
		return item.room.Err()
	}
	return r.close(ctx, roomID, item)
}

// Gate transfers while checking linked rooms and starting termination. New
// transfers from this root cannot open or reuse a child after it starts.
func (r *Rooms) beginRoomClose(ctx context.Context, roomID, requester string, manage bool) (roomInstance, bool, error) {
	if err := ctx.Err(); err != nil {
		return roomInstance{}, false, err
	}
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	r.mu.RLock()
	defer r.mu.RUnlock()
	item, found := r.items[roomID]
	if !found {
		return roomInstance{}, false, ErrNotFound
	}
	if !manage && requester != item.owner {
		return roomInstance{}, false, ErrForbidden
	}
	if err := ctx.Err(); err != nil {
		return roomInstance{}, false, err
	}
	if !r.LeaseActive() || item.room.Closed() {
		return item, false, nil
	}
	if r.creatingParent == roomID {
		return roomInstance{}, false, fmt.Errorf("a linked room is still starting: %w", ErrConflict)
	}
	if r.roomsHoldingDescendants()[roomID] {
		return roomInstance{}, false, fmt.Errorf("a linked room still holds players: %w", ErrConflict)
	}
	interval := time.Second / time.Duration(r.modes[item.definition.Mode].Options.Config.TicksPerSecond)
	deadline := time.Now().Add(max(500*time.Millisecond, 2*interval))
	err := item.room.BeginTermination(netcode.RoomTerminationClosed, deadline)
	if errors.Is(err, netcode.ErrRoomClosed) {
		return item, false, nil
	}
	return item, err == nil, err
}

func (r *Rooms) forceClose(ctx context.Context, id string) error {
	r.admitMu.Lock()
	defer r.admitMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	item, found := r.items[id]
	if !found {
		return ErrNotFound
	}
	return r.close(ctx, id, item)
}

func (r *Rooms) close(ctx context.Context, id string, item roomInstance) error {
	if r.creatingParent == id {
		return netcode.ErrRoomBusy
	}
	// Idle, forced and interrupted close paths must retire linked rooms too.
	// A linked room holds its own seats and delayed result receipts.
	for childID, child := range r.items {
		if child.parentRoom == id {
			if err := r.close(ctx, childID, child); err != nil {
				return err
			}
		}
	}
	var err error
	if _, registered := r.network.Room(id); registered {
		err = r.network.RemoveRoom(id)
	}
	if !item.room.Closed() {
		return err
	}
	for character, placed := range r.placementSnapshot() {
		if placed.room == item.room {
			if save := r.releaseSeat(ctx, id, character); save != nil {
				return errors.Join(err, save)
			}
		}
	}
	var through netcode.Tick
	var ordered []netcode.Tick
	if pending := r.modes[item.definition.Mode].PendingRoomResults; item.definition.Personal &&
		item.worldID != "" && pending != nil {
		if exists, ticks := pending(id); exists {
			through, _ = item.room.State()
			ordered = ticks
		}
	}
	if r.directory != nil {
		if remove := r.directory.removeWithResultBoundary(ctx, id, item.room.Epoch(), through, ordered); remove != nil {
			return errors.Join(err, remove)
		}
	} else if r.store != nil {
		if len(ordered) > 0 {
			source := PersonalResultSource{World: item.worldID, Room: id, Mode: item.definition.Mode, Host: r.node.ID}
			if retire := r.store.retireLocalResults(ctx, source, item.room.Epoch(), through, ordered); retire != nil {
				return errors.Join(err, retire)
			}
		}
		r.recordLocalRoomAnalytics(ctx, item, roomRemovedAnalytics)
	}
	delete(r.items, id)
	r.unindexPersonalMap(item)
	return err
}

func (r *Rooms) Drain(ctx context.Context) error {
	r.mu.Lock()
	r.draining = true
	rooms := slices.Collect(maps.Values(r.items))
	r.mu.Unlock()
	var errorsFound []error
	if r.directory != nil {
		if err := r.directory.stopAllocation(ctx); err != nil {
			errorsFound = append(errorsFound, err)
		}
	}
	for _, item := range rooms {
		if err := item.room.SetAccepting(ctx, false); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
			errorsFound = append(errorsFound, err)
		}
	}
	return errors.Join(errorsFound...)
}

// BeginShutdown stops host allocation and schedules each running room against
// the same deadline. A zero deadline or a lost lease skips the grace period.
// The caller keeps transport and settlement alive while waiting for the deadline.
func (r *Rooms) BeginShutdown(ctx context.Context, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	r.draining = true
	rooms := slices.Collect(maps.Values(r.items))
	r.mu.Unlock()
	if !r.LeaseActive() {
		return nil
	}
	if r.directory != nil {
		if err := r.directory.stopAllocation(ctx); err != nil {
			return err
		}
	}
	var failures []error
	for _, item := range rooms {
		if deadline.IsZero() || !time.Now().Before(deadline) {
			break
		}
		err := item.room.BeginTermination(netcode.RoomTerminationHostShutdown, deadline)
		if errors.Is(err, netcode.ErrInvalidRoomTermination) && !time.Now().Before(deadline) {
			break
		}
		if err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Reap releases placement records once neither the seat nor a reconnect hold
// exists. The runtime room is the source of truth for reservation expiry.
func (r *Rooms) Reap(ctx context.Context) error {
	if !r.reapMu.TryLock() {
		return nil
	}
	defer r.reapMu.Unlock()
	var failures []error
	if err := r.reapRoomAccess(ctx); err != nil {
		failures = append(failures, err)
	}
	now := time.Now()
	for id := range r.placementSnapshot() {
		if err := r.reapCharacter(ctx, id, now); err != nil && !errors.Is(err, netcode.ErrRoomBusy) {
			failures = append(failures, err)
		}
	}
	// Most sweeps have no lifecycle work. Inspect in-memory occupancy first
	// so ordinary admission does not have to yield a host-wide quiet instant.
	r.mu.Lock()
	due := r.roomsDueToRetire(now)
	r.mu.Unlock()
	if len(due) != 0 {
		r.admitMu.Lock()
	} else if !r.admitMu.TryLock() {
		return errors.Join(failures...)
	}
	defer r.admitMu.Unlock()
	for id, until := range r.bans {
		if !time.Now().Before(until) {
			delete(r.bans, id)
		}
	}
	if len(due) == 0 {
		return errors.Join(failures...)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range r.roomsDueToRetire(now) {
		if item, exists := r.items[id]; exists {
			if err := r.close(ctx, id, item); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

// Called with mu held. A linked activity can keep both its source map
// and that map's root alive while participants are away.
func (r *Rooms) roomsHoldingDescendants() map[string]bool {
	parents := make(map[string]bool)
	for _, item := range r.items {
		if item.parentRoom == "" || item.room.Closed() || !occupied(item.room.Occupancy()) {
			continue
		}
		for id := item.parentRoom; id != "" && !parents[id]; id = r.items[id].parentRoom {
			parents[id] = true
		}
	}
	return parents
}

// Called with mu held. Recheck this list after closing the transition barrier.
func (r *Rooms) roomsDueToRetire(now time.Time) []string {
	parentsWithVisitors := r.roomsHoldingDescendants()
	occupiedWorlds := make(map[string]bool)
	for _, item := range r.items {
		if item.worldID != "" && !item.room.Closed() && occupied(item.room.Occupancy()) {
			occupiedWorlds[item.worldID] = true
		}
	}
	var due []string
	for id, item := range r.items {
		if r.creatingParent == id {
			continue
		}
		if item.room.Closed() {
			due = append(due, id)
			continue
		}
		if item.room.Terminating() {
			continue
		}
		if !item.used && now.Before(item.room.EntryDeadline()) {
			continue
		}
		timeout := roomIdleTimeout
		if item.matchRoom {
			timeout = matchIdleTimeout
		}
		occupancy := item.room.Occupancy()
		mode := r.modes[item.definition.Mode]
		retireEmpty := mode.RetireWhenEmpty
		if occupied(occupancy) || occupancy.PendingWorldWork || parentsWithVisitors[id] ||
			mode.KeepWhileWorldOccupied && occupiedWorlds[item.worldID] {
			item.idleSince = now
			r.items[id] = item
		} else if item.used && retireEmpty != nil && retireEmpty(item.definition) || now.Sub(item.idleSince) >= timeout {
			due = append(due, id)
		}
	}
	return due
}

func (r *Rooms) reapCharacter(ctx context.Context, id string, now time.Time) error {
	release, err := r.lockCharacterTransitions(ctx, false, id)
	if err != nil {
		return err
	}
	defer release()
	placed := r.placementOf(id)
	room := placed.room
	if room == nil {
		return nil
	}
	passage := placed.passage
	if passage != nil && !passage.committed && room != passage.target {
		if passage.targetAvailable(now) {
			return r.finishPassage(ctx, id, passage)
		}
		return r.cancelPassage(ctx, id, placed)
	}
	if !slices.ContainsFunc(room.Members(), func(member netcode.RoomMember) bool { return member.Principal == id }) {
		return r.releaseSeat(ctx, room.Name(), id)
	}
	if passage != nil && !passage.committed {
		return r.finishPassage(ctx, id, passage)
	}
	if placed.progress == nil || !r.LeaseActive() || now.Before(placed.progress.nextSave) || !placed.progress.actor.Ready() {
		return nil
	}
	if err := r.checkpoint(ctx, placed, false); err != nil {
		return err
	}
	placed.progress.nextSave = now.Add(checkpointInterval)
	return nil
}

func occupied(room netcode.RoomOccupancy) bool {
	return room.Connected+room.Reconnecting+room.Reserved > 0
}
