package netcode

import (
	"bytes"
	"errors"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

const maxDeferredActionsPerSeat = 16

type deferredAction struct {
	Command     Command
	Ready       Tick
	Observation *ActionHookResult `json:",omitempty"`
}

func (r *Room) actionBufferTicks(duration time.Duration) Tick {
	return Tick(actionBufferTicks(duration, r.config.TicksPerSecond))
}

func actionBufferTicks(duration time.Duration, rate uint32) uint32 {
	return uint32(duration * time.Duration(rate) / time.Second)
}

func retainedActionHistoryTicks(actions map[uint32]registeredAction, rate uint32) uint32 {
	var width uint32
	for _, action := range actions {
		width = max(width, actionBufferTicks(action.info.BufferTime, rate))
	}
	return width
}

func (s *seat) isDeferred(sequence uint64) bool {
	return slices.ContainsFunc(s.deferredActions, func(action deferredAction) bool {
		return action.Command.Sequence == sequence
	})
}

func (r *Room) collectDeferredActions(s *seat, online bool, input *TickInput, actions *roomActionTick) {
	// Keeping the action through a short link interruption gives the original
	// seat its remaining time to reconnect. A departed seat loses its queue.
	remaining := s.deferredActions[:0]
	for _, action := range s.deferredActions {
		command := action.Command
		expired := input.Tick > command.BufferUntil || !online && input.Tick == command.BufferUntil
		if !expired && (!online || action.Ready > input.Tick) {
			remaining = append(remaining, action)
			continue
		}
		if s.actionSeq-command.Sequence < uint64(len(s.results)) {
			// A checkpoint captured before this tick publishes receipts still
			// needs the deferred command's final decision at its original slot.
			s.results[command.Sequence%uint64(len(s.results))] = wire.ActionResult{Epoch: r.epoch, Sequence: command.Sequence}
		}
		if expired {
			observation := ActionHookResult{ActionHookRequest: ActionHookRequest{
				Room: r.name, Epoch: r.epoch, Caller: RoomMember{Actor: s.id, Principal: s.principal},
				Tick: input.Tick, Sequence: command.Sequence, Kind: command.Kind,
			}, Decision: ActionPassed, Payload: command.Payload}
			if action.Observation != nil {
				observation = *action.Observation
			}
			observation.Code = wire.ResultCode_RESULT_CODE_EXPIRED
			actions.denied = append(actions.denied, observation)
		} else {
			command.Buffered = true
			input.Commands = append(input.Commands, command)
			if action.Observation != nil {
				actions.trackObservation(*action.Observation)
			}
		}
	}
	clear(s.deferredActions[len(remaining):])
	s.deferredActions = remaining
}

func (r *Room) stageDeferredActions(input TickInput, frame Frame, actions *roomActionTick) {
	for index, ready := range frame.CommandDeferredUntil {
		if ready == 0 {
			continue
		}
		command := input.Commands[index]
		s := r.seats[command.Actor]
		if s == nil || len(s.deferredActions) == maxDeferredActionsPerSeat ||
			slices.ContainsFunc(s.deferredActions, func(action deferredAction) bool { return action.Command.Kind == command.Kind }) {
			continue // This command gets the frame's normal rejection receipt.
		}
		deferred := deferredAction{Command: command, Ready: ready}
		if observation, ok := actions.pending[actionKey{command.Actor, command.Sequence}]; ok {
			deferred.Observation = &observation
		}
		s.deferredActions = append(s.deferredActions, deferred)
		entry := &s.results[command.Sequence%uint64(len(s.results))]
		if entry.Sequence == command.Sequence {
			// Pending actions are independent of the completed-result ring.
			// Receipt traffic for later sequences may reuse this slot.
			*entry = wire.ActionResult{}
		}
	}
}

func (r *Room) captureBufferedActorFrames(snapshot *checkpointSimulation) error {
	first := snapshot.Tick - Tick(len(snapshot.History)-1)
	var needed []Tick
	for _, s := range r.seats {
		for _, action := range s.deferredActions {
			view := action.Command.originalView()
			if view.FromTick < first {
				needed = append(needed, view.FromTick)
			}
			if view.ToTick < first && view.ToTick != view.FromTick {
				needed = append(needed, view.ToTick)
			}
		}
	}
	if len(needed) == 0 {
		return nil
	}
	slices.Sort(needed)
	r.latest.mu.RLock()
	defer r.latest.mu.RUnlock()
	for _, tick := range slices.Compact(needed) {
		frame, present := r.latest.bufferedActorSample(tick)
		if !present {
			return errors.New("pending room action lost its admitted actor view")
		}
		snapshot.BufferedActors = append(snapshot.BufferedActors, frame)
	}
	return nil
}

func (r *Room) restoreDeferredActions(s *seat, queued []deferredAction) error {
	if len(queued) > maxDeferredActionsPerSeat {
		return errors.New("too many deferred authority checkpoint actions")
	}
	for _, action := range queued {
		command := action.Command
		registration, exists := r.actions[command.Kind]
		window := r.actionBufferTicks(registration.info.BufferTime)
		entry := &s.results[command.Sequence%uint64(len(s.results))]
		if !exists || window == 0 || command.Actor != s.id || command.Sequence == 0 || command.Sequence > s.actionSeq ||
			command.ViewTick > r.tick || command.View != nil && (!command.View.valid() || command.View.ToTick > r.tick) ||
			len(command.Payload) > MaxActionPayload || action.Ready == 0 ||
			action.Ready > command.BufferUntil || command.BufferUntil <= r.tick || command.BufferUntil-r.tick > window ||
			entry.Sequence == command.Sequence || slices.ContainsFunc(s.deferredActions, func(existing deferredAction) bool {
			return existing.Command.Kind == command.Kind || existing.Command.Sequence == command.Sequence
		}) {
			return errors.New("invalid deferred authority checkpoint action")
		}
		view := command.originalView()
		// Recovery has not published the history yet. Its actor samples must
		// cover each view endpoint already admitted by the previous host.
		_, hasFrom := r.latest.bufferedActorSample(view.FromTick)
		_, hasTo := r.latest.bufferedActorSample(view.ToTick)
		if !hasFrom || !hasTo {
			return errors.New("deferred authority checkpoint action has no actor view")
		}
		if observation := action.Observation; observation != nil &&
			(registration.after == nil || observation.Room != r.name || observation.Epoch != r.epoch ||
				observation.Caller.Actor != s.id || observation.Caller.Principal != s.principal ||
				observation.Sequence != command.Sequence || observation.Kind != command.Kind ||
				observation.Decision != ActionPassed || observation.Code != wire.ResultCode_RESULT_CODE_UNSPECIFIED ||
				len(observation.OriginalPayload) > MaxActionPayload || !bytes.Equal(observation.Payload, command.Payload) ||
				len(observation.Reply) != 0 || observation.Tick == 0 || observation.Tick > r.tick) {
			return errors.New("invalid deferred authority checkpoint action observation")
		}
		s.deferredActions = append(s.deferredActions, action)
	}
	return nil
}
