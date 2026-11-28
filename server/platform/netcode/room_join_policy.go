package netcode

import (
	"errors"
	"slices"
)

const maxJoinDenialReasons = 16
const maxJoinDenialReasonBytes = 48

// RoomJoinAttempt contains authenticated seat identity and the latest
// successfully committed simulation state, before changing the seat on this tick.
// The projection can be retained and does not expose runtime state for mutation.
type RoomJoinAttempt struct {
	RoomPluginPeer
	Authority RoomJoinState
}

type RoomJoinState struct {
	Tick Tick

	actors  []ActorState
	records []RoomRecord
}

func (state RoomJoinState) Actor(id ActorID) (ActorState, bool) {
	actor, found := findActor(state.actors, id)
	return actor.clone(), found
}

// Record returns a copy of a room-global record in the committed tick.
func (state RoomJoinState) Record(collection, id string) (RoomRecord, bool) {
	index, found := slices.BinarySearchFunc(state.records, RoomRecord{Collection: collection, ID: id}, compareRecordKey)
	if !found {
		return RoomRecord{}, false
	}
	record := state.records[index]
	record.Data = slices.Clone(record.Data)
	record.projectionGeneration = 0
	return record, true
}

type RoomJoinDecision struct {
	Allow  bool
	Reason string
}

type roomJoinGuard struct {
	operation string
	evaluate  func(RoomJoinAttempt) RoomJoinDecision
	reasons   map[string]struct{}
}

func newRoomJoinGuard(operation string, authorize func(RoomJoinAttempt) RoomJoinDecision, reasons []string) (roomJoinGuard, error) {
	guard := roomJoinGuard{operation: operation, evaluate: authorize, reasons: make(map[string]struct{}, len(reasons))}
	if len(reasons) > maxJoinDenialReasons || authorize == nil {
		return roomJoinGuard{}, errors.New("invalid room join policy registration")
	}
	for _, reason := range reasons {
		if !validJoinDenialReason(reason) {
			return roomJoinGuard{}, errors.New("invalid room join denial reason")
		}
		if _, duplicate := guard.reasons[reason]; duplicate {
			return roomJoinGuard{}, errors.New("duplicate room join denial reason")
		}
		guard.reasons[reason] = struct{}{}
	}
	return guard, nil
}

func validJoinDenialReason(reason string) bool {
	if len(reason) == 0 || len(reason) > maxJoinDenialReasonBytes || reason[0] < 'a' || reason[0] > 'z' {
		return false
	}
	for _, c := range []byte(reason) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func (guard roomJoinGuard) decide(attempt RoomJoinAttempt) (decision RoomJoinDecision, err error) {
	defer recoverRoomPanic(&err, &guard.operation, attempt.Tick)
	decision = guard.evaluate(attempt)
	if _, registered := guard.reasons[decision.Reason]; !registered || decision.Allow {
		decision.Reason = ""
	}
	return decision, nil
}

func (r *Room) allowJoin(peer RoomPluginPeer) (RoomJoinDecision, error) {
	if len(r.plugins.guards) == 0 {
		return RoomJoinDecision{Allow: true}, nil
	}
	prior := r.latest.frames[r.tick%Tick(len(r.latest.frames))]
	attempt := RoomJoinAttempt{RoomPluginPeer: peer, Authority: RoomJoinState{Tick: r.tick, actors: prior.actors, records: prior.records}}
	for _, guard := range r.plugins.guards {
		decision, err := guard.decide(attempt)
		if err != nil || !decision.Allow {
			return decision, err
		}
	}
	return RoomJoinDecision{Allow: true}, nil
}
