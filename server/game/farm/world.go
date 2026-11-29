package farm

import (
	_ "embed"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	Mode             = "farm"
	ReplayRuleset    = "farm/v1"
	graphCollection  = "farm.graph"
	PlotCount        = 6
	GrowTime         = 5 * time.Second
	plotChangesEvent = 1
	plotPlanted      = 1
	plotHarvested    = 2
)

//go:embed state.schema.json
var stateDefinition []byte

var StateSchema = func() *netcode.StateGraph {
	schema, err := netcode.ParseStateGraph(stateDefinition)
	if err != nil {
		panic(err)
	}
	return schema
}()

type Crop struct {
	Planter string    `json:"planter"`
	ReadyAt time.Time `json:"ready_at"`
}

type State struct {
	Plots map[string]Crop `json:"plots"`
}

func ValidPlot(id string) bool { return len(id) == 1 && id[0] >= '1' && id[0] < '1'+PlotCount }

func Load(data []byte) (State, error) {
	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return state, err
	}
	if state.Plots == nil {
		return state, errors.New("farm plots are required")
	}
	for id, crop := range state.Plots {
		if !ValidPlot(id) || len(crop.Planter) == 0 || len(crop.Planter) > 64 || crop.ReadyAt.IsZero() {
			return state, errors.New("invalid planted plot")
		}
	}
	return state, nil
}

type world struct {
	rate          uint32
	players       map[netcode.ActorID]netcode.ActorState
	records       []netcode.RoomRecord
	plotsDocument json.RawMessage
	plots         map[string]Crop
	projection    roomState
	graph         *netcode.BoundStateGraph
}

type roomState struct {
	ID    string
	Plots map[string]*cropState
}

type cropState struct {
	ID      string
	Planter string
	ReadyAt string `json:"ready_at"`
}

func cropNodeID(plot string) string { return "crop-" + plot }

func NewWorld(initial []byte) (netcode.World, error) {
	w := &world{rate: netcode.DefaultRoomConfig().TicksPerSecond, players: make(map[netcode.ActorID]netcode.ActorState),
		projection: roomState{ID: "farm"}}
	graph, err := StateSchema.Bind(0, &w.projection)
	if err != nil {
		return nil, err
	}
	w.graph = graph
	if err := w.load(initial); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *world) load(data []byte) error {
	state, err := Load(data)
	if err != nil {
		return err
	}
	w.projection.Plots = make(map[string]*cropState, len(state.Plots))
	for id, crop := range state.Plots {
		w.projection.Plots[id] = &cropState{ID: cropNodeID(id), Planter: crop.Planter, ReadyAt: crop.ReadyAt.UTC().Format(time.RFC3339Nano)}
	}
	w.records, err = w.graph.AppendRecords(nil)
	if err != nil {
		return err
	}
	w.plots = state.Plots
	w.plotsDocument = slices.Clone(data)
	return nil
}

type replayState struct {
	TickRate uint32
	Players  map[netcode.ActorID]netcode.ActorState
	Farm     json.RawMessage
}

func (w *world) SaveReplayState() ([]byte, error) {
	return json.Marshal(replayState{TickRate: w.rate, Players: w.players, Farm: w.plotsDocument})
}

func (w *world) RestoreReplayState(data []byte) error {
	var state replayState
	if err := json.Unmarshal(data, &state); err != nil {
		return err
	}
	if state.TickRate != w.rate || state.Players == nil {
		return errors.New("invalid farm replay checkpoint")
	}
	for id, actor := range state.Players {
		if id == 0 || actor.ID != id {
			return errors.New("invalid farm replay player")
		}
	}
	if err := w.load(state.Farm); err != nil {
		return err
	}
	w.players = state.Players
	return nil
}

func (w *world) TickRate() uint32 { return w.rate }
func (w *world) SetTickRate(rate uint32) error {
	w.rate = rate
	return nil
}
func (w *world) Close() error { return nil }

func (w *world) InitialFrame() (netcode.Frame, error) {
	return netcode.Frame{Records: w.records}, nil
}

func (w *world) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	var events []netcode.WorldEvent
	if input.WorldState != nil {
		previous := w.plots
		if err := w.load(input.WorldState.Data); err != nil {
			return netcode.Frame{}, err
		}
		if changes := plotChanges(previous, w.plots); len(changes) != 0 {
			events = []netcode.WorldEvent{{Kind: plotChangesEvent, Payload: changes, AfterRecords: true}}
		}
	}
	for _, seat := range input.Seats {
		if seat.Join {
			w.players[seat.Actor] = combat.WithView(netcode.ActorState{ID: seat.Actor}, &combat.View{Health: 1, MaxHealth: 1})
		} else {
			delete(w.players, seat.Actor)
		}
	}
	frame := netcode.Frame{Records: w.records, Events: events, Actors: make([]netcode.ActorState, 0, len(w.players)),
		CommandApplied: make([]bool, len(input.Commands))}
	for _, actor := range w.players {
		frame.Actors = append(frame.Actors, actor)
	}
	return frame, nil
}

func plotChanges(previous, current map[string]Crop) []byte {
	var changes []byte
	for index := 1; index <= PlotCount; index++ {
		id := strconv.Itoa(index)
		before, after := previous[id], current[id]
		if before.Planter == after.Planter && before.ReadyAt.Equal(after.ReadyAt) {
			continue
		}
		operation := byte(plotPlanted)
		if after.Planter == "" {
			operation = plotHarvested
		}
		changes = append(changes, byte(index), operation)
	}
	return changes
}
