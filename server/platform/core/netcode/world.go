package netcode

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"

	"google.golang.org/protobuf/encoding/protowire"
)

const (
	ProtocolVersion          = 1
	MaxPacketBytes           = 64 * 1024
	MaxActionPayload         = 512
	MaxActionResponseBytes   = 512
	MaxTicketBytes           = 2048
	MaxRoomNameBytes         = 64
	MaxRoomPlayers           = 64
	MaxRoomActors            = 256
	MaxRoomEventsPerTick     = 2_048
	MaxSeatDataBytes         = 16 * 1024
	resumeTokenBytes         = 32
	MaxInitialBytes          = 16 << 20 // trusted room configuration and authored map data
	defaultRoomEventsPerTick = 64
)

type Tick uint64
type ActorID uint32

type Direction struct {
	X, Z int32
}

type SpatialPosition struct {
	X int32 `json:"x"`
	Y int32 `json:"y,omitempty"`
	Z int32 `json:"z"`
}

// ActorStatus is the public projection selected by the world. The identifier
// belongs to the mode. The exclusive expiry uses the room clock; zero is indefinite.
type ActorStatus struct {
	ID            uint32
	ExpiresAtTick Tick
}

type ActorState struct {
	ID               ActorID
	ControlledBy     ActorID `json:",omitempty"`
	X, Z             int32
	Y                int32 `json:",omitempty"`
	Space            uint32
	MotionRevision   uint32
	MoveUnitsPerTick int32
	Data             []byte            `json:",omitempty"`
	Statuses         []ActorStatus     `json:",omitempty"`
	Origin           *PredictionOrigin `json:",omitempty"`
	// SeatData is a mode-defined server checkpoint carried by the controlled actor.
	SeatData []byte `json:",omitempty"`
}

func (a ActorState) clone() ActorState {
	a.Data = slices.Clone(a.Data)
	a.Statuses = slices.Clone(a.Statuses)
	a.Origin = a.Origin.clone()
	a.SeatData = slices.Clone(a.SeatData)
	return a
}

// ActorCheckpoint keeps the last completed authoritative state for one
// admission. The host can read it after the seat or the whole room closes.
type ActorCheckpoint struct {
	state atomic.Pointer[ActorState]
}

func (c *ActorCheckpoint) Ready() bool { return c.state.Load() != nil }

func (c *ActorCheckpoint) Latest() (ActorState, bool) {
	state := c.state.Load()
	if state == nil {
		return ActorState{}, false
	}
	return state.clone(), true
}

// EventPosition scopes delivery to seats in this position's RecordGrid neighborhood.
// An event uses Area for server-side routing; its gameplay payload is mode-defined.
type EventPosition struct {
	Space uint32
	X, Z  int32
}

type WorldEvent struct {
	Kind           uint32
	Source, Target ActorID
	Value          int32
	// Payload is sent to authorized observers. ServerData is reserved for
	// trusted event consumers and participates in replay verification.
	Payload    []byte
	ServerData []byte         `json:",omitempty"`
	Area       *EventPosition `json:",omitempty"`
	// AfterRecords waits for the receiver's complete record view for this tick.
	AfterRecords bool `json:",omitempty"`
	// Unreliable allows the notice to be dropped. It cannot wait for records.
	Unreliable bool `json:",omitempty"`
	// Recipients restricts delivery to particular seats within the visible audience.
	Recipients *EventRecipients `json:",omitempty"`
	// Origin identifies a presentation consequence of a validated gameplay input.
	Origin *PredictionOrigin `json:",omitempty"`
}

func (event WorldEvent) cloneData() WorldEvent {
	event.Payload = slices.Clone(event.Payload)
	event.ServerData = slices.Clone(event.ServerData)
	event.Origin = event.Origin.clone()
	if event.Area != nil {
		position := *event.Area
		event.Area = &position
	}
	return event
}

func hasPositionedEvents(events []WorldEvent) bool {
	return slices.ContainsFunc(events, func(event WorldEvent) bool { return event.Area != nil })
}

type SeatChange struct {
	Actor   ActorID
	Join    bool
	Initial []byte `json:",omitempty"`
}

type PlayerInput struct {
	Actor ActorID
	Move  Direction
	// Position is the newest proposal consumed this tick, if the client sent one.
	Position *SpatialPosition `json:",omitempty"`
	// Observing includes an attached peer waiting for its first current baseline.
	Observing bool `json:",omitempty"`
	// Link identifies the current attachment to a retained seat.
	Link uint64 `json:",omitempty"`
	// ObservedSnapshot is the latest authority snapshot reported by this link.
	ObservedSnapshot Tick `json:",omitempty"`
	// SceneReady is the application confirmation for the current attachment.
	SceneReady bool `json:",omitempty"`
}

// StepInput is one ordered, mode-defined sample consumed during this world tick.
// ClientTick describes the client's prediction timeline. The server owns TickInput.Tick.
type StepInput struct {
	Actor      ActorID
	Sequence   uint64
	ClientTick Tick
	Payload    []byte
}

type Command struct {
	Actor           ActorID
	ControlledActor ActorID `json:",omitempty"`
	Sequence        uint64
	Kind            uint32
	ViewTick        Tick
	Payload         []byte
	View            *RenderView `json:",omitempty"`
	// BufferUntil is the last server tick on which this command may execute
	// after a deferral. The room derives it from arrival, never the client tick.
	BufferUntil Tick `json:",omitempty"`
	// Buffered marks a server retry of an already-admitted command. It keeps
	// the original trusted view even after the normal rewind window passes it.
	Buffered bool `json:",omitempty"`
}

// CanDefer reports whether the room grants this command time to wait for ready.
func (c Command) CanDefer(now, ready Tick) bool { return ready > now && ready <= c.BufferUntil }

// TickInput lists departures, admissions, held movement and one-shot commands.
// The room orders each list by actor ID and commands by sequence within an actor.
type TickInput struct {
	Tick     Tick
	Seats    []SeatChange
	Players  []PlayerInput
	Commands []Command
	// WallTimeMS is sampled by the room before stepping. Replay preserves it
	// for gameplay state whose expiry continues while a room is offline.
	WallTimeMS int64 `json:",omitempty"`
	// AdmissionsPending covers unexpired reservations and a live entry window.
	// Replay uses the recorded value so a mode never consults wall time in Step.
	AdmissionsPending    bool             `json:",omitempty"`
	EntryDeadlineReached bool             `json:",omitempty"`
	Inputs               []StepInput      `json:",omitempty"`
	WorldState           *WorldStateInput `json:",omitempty"`
	// InitialWorldData is trusted instance data recorded on the first tick.
	InitialWorldData []byte `json:",omitempty"`
	// Signals follow server admission order. Replay supplies the same requests.
	Signals []RoomSignal `json:",omitempty"`
	// Termination announces a planned close on its first authoritative tick.
	Termination *RoomTermination `json:",omitempty"`
	// ChunkChanges are the sorted residency transitions from the preceding
	// authoritative frame. Journal playback supplies these same scheduling inputs.
	ChunkChanges []ChunkChange `json:",omitempty"`
}

// WorldStateInput is a complete revision of trusted data from outside the
// simulation. Replay supplies the same input on the same tick.
type WorldStateInput struct {
	Revision uint64
	Data     []byte
}

type Frame struct {
	Actors []ActorState
	Events []WorldEvent
	// PendingWorldWork keeps an otherwise empty room alive while a bounded
	// authoritative effect already in progress completes.
	PendingWorldWork bool `json:",omitempty"`
	// One decision for each Command, in input order. False reports a rule rejection.
	CommandApplied []bool
	// Optional parallel decisions. A nonzero tick requests a new attempt with
	// the same sequence after that tick begins. The world must not apply any
	// effects of the command or return a reply when requesting a deferral.
	CommandDeferredUntil []Tick `json:",omitempty"`
	// Optional replies in command order. An empty slice sends status-only receipts.
	CommandResponses [][]byte `json:",omitempty"`
	// One result for each RoomSignal, in input order. Results are never sent to peers.
	SignalResults []RoomSignalResult `json:",omitempty"`
	// KickActors closes existing seats after this frame commits. The next
	// tick receives the departures. Actors must be distinct current players.
	KickActors []ActorID `json:",omitempty"`
	// Records are the current values of the world's gameplay state.
	Records []RoomRecord `json:",omitempty"`
	// A regional world seeds the index in InitialFrame, then emits only changes.
	RegionChanges []RegionChange `json:",omitempty"`
	// The room fills this in on tick zero from RegionalWorld.RecordGrid.
	RegionGrid *RecordGrid `json:",omitempty"`
}

// History provides immutable actor state from ticks preceding the current Step.
// Requests are clamped to available history. The return tick identifies the sample used.
type History interface {
	ActorAt(tick Tick, actor ActorID) (state ActorState, sampledTick Tick, found bool)
}

// RecordHistory extends the room and replay history to named gameplay data.
// RecordAt returns a private copy and reports the tick sampled after clamping.
type RecordHistory interface {
	History
	RecordAt(tick Tick, collection, id string) (record RoomRecord, sampledTick Tick, found bool)
}

// RegionalHistory also returns the historical placement of a regional value.
// A sampled global or absent key has no regional placement.
type RegionalHistory interface {
	RecordHistory
	RegionAt(tick Tick, collection, id string) (record RegionChange, sampledTick Tick, found bool)
}

// World belongs to one room. Step uses only its state, the tick input and the
// provided history. The input and history are read-only for the duration of Step.
// A factory uses initial data for configuration and any RNG seed. The room
// copies returned frame data before advancing again.
type World interface {
	TickRate() uint32
	InitialFrame() (Frame, error)
	Step(input TickInput, history History) (Frame, error)
	Close() error
}

type WorldFactory func(initial []byte) (World, error)

type RoomConfig struct {
	TicksPerSecond                uint32
	MoveIntervalTicks             uint32
	SnapshotIntervalTicks         uint32
	RecordIntervalTicks           uint32 // Zero publishes records only on explicit requests and admission.
	RecordProjectionIntervalTicks uint32 // Zero follows reliable record publication.
	MoveTimeoutTicks              uint32
	ResumeTicks                   uint32
	RewindTicks                   uint32
	MaxActionAgeTicks             uint32
	MaxActionLeadTicks            uint32
	MaxPlayers                    int
	MaxActors                     int
	MaxEventsPerTick              int
	InboxSize                     int
	PeerInboxSize                 int
	ReliableQueueSize             int
	ResultHistorySize             int
	InputQueueSize                int
	InputsPerTick                 int
	MaxViewExtrapolationTicks     uint32
}

// EffectiveRecordProjectionIntervalTicks reports the startup cadence. Zero
// indicates that inherited publication is driven by manual record requests.
func (c RoomConfig) EffectiveRecordProjectionIntervalTicks() uint32 {
	if c.RecordProjectionIntervalTicks == 0 {
		return c.RecordIntervalTicks
	}
	return c.RecordProjectionIntervalTicks
}

func DefaultRoomConfig() RoomConfig {
	return RoomConfig{
		TicksPerSecond: 60, MoveIntervalTicks: 2, SnapshotIntervalTicks: 3, RecordIntervalTicks: 1,
		MoveTimeoutTicks: 12, ResumeTicks: 900, RewindTicks: 18,
		MaxActionAgeTicks: 60, MaxActionLeadTicks: 12,
		MaxPlayers: 8, MaxActors: 64, MaxEventsPerTick: defaultRoomEventsPerTick,
		InboxSize: 512, PeerInboxSize: 32, ReliableQueueSize: 128, ResultHistorySize: 128,
		InputQueueSize: 32, InputsPerTick: 1,
		MaxViewExtrapolationTicks: 2,
	}
}

// Validate checks the timing relationships and resource limits for a room.
func (c RoomConfig) Validate() error { return c.validate() }

func (c RoomConfig) validate() error {
	if c.TicksPerSecond == 0 || c.TicksPerSecond > 240 ||
		c.MoveIntervalTicks == 0 || c.MoveIntervalTicks > c.TicksPerSecond ||
		c.SnapshotIntervalTicks == 0 || c.SnapshotIntervalTicks > c.TicksPerSecond ||
		c.MoveTimeoutTicks < c.MoveIntervalTicks || c.MoveTimeoutTicks > c.TicksPerSecond*5 ||
		c.ResumeTicks == 0 || c.ResumeTicks > c.TicksPerSecond*600 ||
		c.RewindTicks > c.TicksPerSecond*3 || c.MaxViewExtrapolationTicks > 30 ||
		c.MaxActionAgeTicks == 0 || c.MaxActionAgeTicks > c.TicksPerSecond*10 ||
		c.MaxActionLeadTicks > c.TicksPerSecond*2 {
		return errors.New("invalid room timing")
	}
	if c.InputQueueSize < 0 || c.InputQueueSize > 128 ||
		c.InputQueueSize == 0 && (c.InputsPerTick < 0 || c.InputsPerTick > 1) ||
		c.InputQueueSize > 0 && (c.InputsPerTick < 1 || c.InputsPerTick > c.InputQueueSize) {
		return errors.New("invalid fixed-step input limits")
	}
	if c.MaxPlayers < 1 || c.MaxPlayers > MaxRoomPlayers || c.MaxActors < c.MaxPlayers || c.MaxActors > MaxRoomActors ||
		c.MaxEventsPerTick < 1 || c.MaxEventsPerTick > MaxRoomEventsPerTick ||
		c.InboxSize < c.MaxPlayers || c.InboxSize > 4096 ||
		c.PeerInboxSize < 2 || c.PeerInboxSize > min(c.InboxSize, 128) ||
		c.ReliableQueueSize < c.PeerInboxSize+2 || c.ReliableQueueSize > 1024 ||
		c.ResultHistorySize < c.PeerInboxSize || c.ResultHistorySize > 1024 {
		return errors.New("invalid room capacity")
	}
	return nil
}

func prepareWorld(config RoomConfig, initial []byte, factory WorldFactory) (_ World, frame Frame, err error) {
	if factory == nil || len(initial) > MaxInitialBytes {
		return nil, Frame{}, errors.New("world factory and valid initial data are required")
	}
	var world World
	defer func() {
		if err != nil && world != nil {
			err = errors.Join(err, closeWorld(world))
		}
	}()
	operation := "create world"
	defer recoverRoomPanic(&err, &operation, 0)
	created, err := factory(slices.Clone(initial))
	if err != nil {
		return nil, Frame{}, err
	}
	world = created
	if world == nil {
		return nil, Frame{}, errors.New("world factory returned nil")
	}
	operation = "check world tick rate"
	rate := world.TickRate()
	if adjustable, ok := world.(interface{ SetTickRate(uint32) error }); ok && rate != config.TicksPerSecond {
		operation = "set world tick rate"
		if err := adjustable.SetTickRate(config.TicksPerSecond); err != nil {
			return nil, Frame{}, err
		}
		operation = "check world tick rate"
		rate = world.TickRate()
	}
	if rate != config.TicksPerSecond {
		return nil, Frame{}, errors.New("world tick rate differs from room tick rate")
	}
	if configurable, ok := world.(interface{ ConfigureRoom(RoomConfig) error }); ok {
		operation = "configure world resource limits"
		if err := configurable.ConfigureRoom(config); err != nil {
			return nil, Frame{}, err
		}
	}
	operation = "initialize world frame"
	frame, err = world.InitialFrame()
	if err == nil && frame.RegionGrid != nil {
		err = errors.New("the room sets RegionGrid from RegionalWorld.RecordGrid")
	}
	if err == nil {
		if regional, ok := world.(RegionalWorld); ok {
			operation = "initialize regional grid"
			grid := regional.RecordGrid()
			if err = grid.Validate(); err == nil {
				frame.RegionGrid = &grid
			}
		}
	}
	if err == nil {
		operation = "validate initial frame"
		frame, err = normalizeFrame(frame, TickInput{}, config)
	}
	if err == nil {
		err = newRegionIndex(frame.RegionGrid).validate(frame)
	}
	if err != nil {
		return nil, Frame{}, err
	}
	return world, frame, nil
}

func normalizeFrame(frame Frame, input TickInput, config RoomConfig) (Frame, error) {
	if len(frame.Actors) > config.MaxActors || len(frame.Events) > config.MaxEventsPerTick ||
		len(frame.CommandApplied) != len(input.Commands) {
		return Frame{}, fmt.Errorf("invalid world output sizes at tick %d", input.Tick)
	}
	frame.Actors = slices.Clone(frame.Actors)
	slices.SortFunc(frame.Actors, func(a, b ActorState) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		default:
			return 0
		}
	})
	// A Welcome can always defer its regional records. Reserve room for its
	// contract and envelope, and for the worst-case ordinary scalar actor fields
	// (including their length prefix). Check game data, origins and statuses
	// before publishing, even when all actors become visible to the same seat.
	remainingBytes := MaxPacketBytes - maxStateContractsBytes - 512 - len(frame.Actors)*80
	var actorOrigins predictionOrigins
	var lastID ActorID
	var controllers map[ActorID]bool
	for i := range frame.Actors {
		actor := &frame.Actors[i]
		if actor.ID <= lastID || actor.MoveUnitsPerTick < 0 {
			return Frame{}, fmt.Errorf("invalid actor %d at tick %d", actor.ID, input.Tick)
		}
		lastID = actor.ID
		if actor.ControlledBy != 0 {
			if controllers == nil {
				controllers = make(map[ActorID]bool)
			}
			if _, shadows := findActor(frame.Actors, actor.ControlledBy); shadows || controllers[actor.ControlledBy] {
				return Frame{}, fmt.Errorf("more than one actor identifies seat %d at tick %d", actor.ControlledBy, input.Tick)
			}
			controllers[actor.ControlledBy] = true
		}
		if len(actor.SeatData) > MaxSeatDataBytes {
			return Frame{}, fmt.Errorf("actor %d checkpoint data exceeds budget at tick %d", actor.ID, input.Tick)
		}
		actor.SeatData = slices.Clone(actor.SeatData)
		if actor.Origin != nil {
			if err := actorOrigins.add(actor.Origin); err != nil {
				return Frame{}, fmt.Errorf("actor %d at tick %d: %w", actor.ID, input.Tick, err)
			}
			remainingBytes -= actor.Origin.actorWireBytes()
			if remainingBytes < 0 {
				return Frame{}, fmt.Errorf("actor prediction origins exceed snapshot budget at tick %d", input.Tick)
			}
			actor.Origin = actor.Origin.clone()
		}
		if len(actor.Data) > 0 {
			remainingBytes -= 1 + protowire.SizeBytes(len(actor.Data))
			if remainingBytes < 0 {
				return Frame{}, fmt.Errorf("actor data exceeds snapshot budget at tick %d", input.Tick)
			}
			actor.Data = slices.Clone(actor.Data)
		}
		if len(actor.Statuses) == 0 {
			continue
		}
		// A nonzero id takes at least four bytes with both protobuf tags.
		if len(actor.Statuses) > remainingBytes/4 {
			return Frame{}, fmt.Errorf("public actor statuses exceed snapshot budget at tick %d", input.Tick)
		}
		actor.Statuses = slices.Clone(actor.Statuses)
		slices.SortFunc(actor.Statuses, func(a, b ActorStatus) int { return cmp.Compare(a.ID, b.ID) })
		var previous uint32
		for _, status := range actor.Statuses {
			if status.ID <= previous || status.ExpiresAtTick != 0 && status.ExpiresAtTick <= input.Tick {
				return Frame{}, fmt.Errorf("invalid public status on actor %d at tick %d", actor.ID, input.Tick)
			}
			previous = status.ID
			// status payload fits a one-byte length; its outer tag also takes one byte.
			remainingBytes -= 3 + protowire.SizeVarint(uint64(status.ID))
			if status.ExpiresAtTick != 0 {
				remainingBytes -= 1 + protowire.SizeVarint(uint64(status.ExpiresAtTick))
			}
		}
		if remainingBytes < 0 {
			return Frame{}, fmt.Errorf("public actor statuses exceed snapshot budget at tick %d", input.Tick)
		}
	}
	for _, player := range input.Players {
		if _, ok := findControlledActor(frame.Actors, player.Actor); !ok {
			return Frame{}, fmt.Errorf("actor %d missing at tick %d", player.Actor, input.Tick)
		}
	}
	frame.Events = slices.Clone(frame.Events)
	var eventOrigins predictionOrigins
	immediateBytes, gatedBytes := eventEnvelopeBytes, eventEnvelopeBytes
	for i := range frame.Events {
		event := &frame.Events[i]
		if event.Kind == 0 || len(event.Payload) > MaxActionPayload {
			return Frame{}, fmt.Errorf("invalid world event at tick %d", input.Tick)
		}
		if event.Unreliable && event.AfterRecords {
			return Frame{}, fmt.Errorf("record-dependent world event requires reliable delivery at tick %d", input.Tick)
		}
		// Each reliable lane sends one batch per source tick. Validate the
		// whole projection before any seat can receive it.
		switch {
		case event.AfterRecords:
			gatedBytes += eventItemOverheadBytes + len(event.Payload)
			if gatedBytes > maxRecordEventPacketBytes {
				return Frame{}, fmt.Errorf("record-dependent world events exceed packet budget at tick %d", input.Tick)
			}
		case !event.Unreliable:
			immediateBytes += eventItemOverheadBytes + len(event.Payload)
			if immediateBytes > MaxPacketBytes {
				return Frame{}, fmt.Errorf("immediate world events exceed packet budget at tick %d", input.Tick)
			}
		}
		if event.Origin != nil {
			if err := eventOrigins.add(event.Origin); err != nil {
				return Frame{}, fmt.Errorf("world event %d at tick %d: %w", i, input.Tick, err)
			}
		}
		*event = event.cloneData()
		var valid bool
		event.Recipients, valid = normalizeEventRecipients(event.Recipients)
		if !valid {
			return Frame{}, fmt.Errorf("invalid world event recipients at tick %d", input.Tick)
		}
	}
	frame.CommandApplied = slices.Clone(frame.CommandApplied)
	if len(frame.CommandDeferredUntil) != 0 && len(frame.CommandDeferredUntil) != len(input.Commands) {
		return Frame{}, fmt.Errorf("wrong number of room action deferrals at tick %d", input.Tick)
	}
	if len(frame.CommandResponses) != 0 && len(frame.CommandResponses) != len(input.Commands) {
		return Frame{}, fmt.Errorf("wrong number of room action responses at tick %d", input.Tick)
	}
	frame.CommandResponses = slices.Clone(frame.CommandResponses)
	for i, payload := range frame.CommandResponses {
		if len(payload) > MaxActionResponseBytes {
			return Frame{}, fmt.Errorf("room action response too large at tick %d", input.Tick)
		}
		frame.CommandResponses[i] = slices.Clone(payload)
	}
	frame.CommandDeferredUntil = slices.Clone(frame.CommandDeferredUntil)
	for i, ready := range frame.CommandDeferredUntil {
		if ready != 0 && (!input.Commands[i].CanDefer(input.Tick, ready) || frame.CommandApplied[i] ||
			len(frame.CommandResponses) != 0 && len(frame.CommandResponses[i]) != 0) {
			return Frame{}, fmt.Errorf("invalid room action deferral at tick %d", input.Tick)
		}
	}
	if len(frame.SignalResults) != len(input.Signals) {
		return Frame{}, fmt.Errorf("wrong number of room signal results at tick %d", input.Tick)
	}
	frame.SignalResults = slices.Clone(frame.SignalResults)
	for i := range frame.SignalResults {
		result := &frame.SignalResults[i]
		if len(result.Payload) > MaxRoomSignalBytes {
			return Frame{}, fmt.Errorf("room signal result too large at tick %d", input.Tick)
		}
		result.Payload = slices.Clone(result.Payload)
	}
	var err error
	frame.KickActors, err = normalizeWorldKicks(frame.KickActors, input, config.MaxPlayers)
	if err != nil {
		return Frame{}, err
	}
	records, err := normalizeRecords(frame.Records)
	if err != nil {
		return Frame{}, fmt.Errorf("invalid world records at tick %d: %w", input.Tick, err)
	}
	frame.Records = records
	if input.Tick != 0 && frame.RegionGrid != nil {
		return Frame{}, errors.New("the room sets RegionGrid from RegionalWorld.RecordGrid")
	}
	frame.RegionChanges, err = normalizeRegionChanges(frame.RegionChanges, input.Tick, frame.RegionGrid)
	if err != nil {
		return Frame{}, fmt.Errorf("invalid regional records at tick %d: %w", input.Tick, err)
	}
	return frame, nil
}

func findControlledActor(actors []ActorState, seat ActorID) (ActorState, bool) {
	if seat == 0 {
		return ActorState{}, false
	}
	if actor, found := findActor(actors, seat); found && actor.ControlledBy == 0 {
		return actor, true
	}
	for _, actor := range actors {
		if actor.ControlledBy == seat {
			return actor, true
		}
	}
	return ActorState{}, false
}

func findActor(actors []ActorState, id ActorID) (ActorState, bool) {
	index, ok := slices.BinarySearchFunc(actors, id, func(actor ActorState, target ActorID) int {
		switch {
		case actor.ID < target:
			return -1
		case actor.ID > target:
			return 1
		default:
			return 0
		}
	})
	if !ok {
		return ActorState{}, false
	}
	return actors[index], true
}
