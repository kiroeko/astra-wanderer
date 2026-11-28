package farm

import (
	"encoding/json"
	"errors"
	"time"

	netcode "github.com/kiroeko/astra-wanderer/server"
)

const (
	Mode       = "farm"
	Collection = "farm.plot"
	PlotCount  = 6
	GrowTime   = 5 * time.Second
)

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
	players map[netcode.ActorID]netcode.ActorState
	records []netcode.RoomRecord
}

func NewWorld(initial []byte) (netcode.World, error) {
	w := &world{players: make(map[netcode.ActorID]netcode.ActorState)}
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
	records := make([]netcode.RoomRecord, 0, len(state.Plots))
	for id, crop := range state.Plots {
		value, err := json.Marshal(crop)
		if err != nil {
			return err
		}
		records = append(records, netcode.RoomRecord{Collection: Collection, ID: id, Data: value})
	}
	w.records = records
	return nil
}

func (w *world) TickRate() uint32 { return netcode.DefaultRoomConfig().TicksPerSecond }
func (w *world) Close() error     { return nil }

func (w *world) InitialFrame() (netcode.Frame, error) {
	return netcode.Frame{Records: w.records}, nil
}

func (w *world) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	if input.WorldState != nil {
		if err := w.load(input.WorldState.Data); err != nil {
			return netcode.Frame{}, err
		}
	}
	for _, seat := range input.Seats {
		if seat.Join {
			w.players[seat.Actor] = netcode.ActorState{ID: seat.Actor, Health: 1, MaxHealth: 1}
		} else {
			delete(w.players, seat.Actor)
		}
	}
	frame := netcode.Frame{Records: w.records, Actors: make([]netcode.ActorState, 0, len(w.players)),
		CommandApplied: make([]bool, len(input.Commands))}
	for _, actor := range w.players {
		frame.Actors = append(frame.Actors, actor)
	}
	return frame, nil
}
