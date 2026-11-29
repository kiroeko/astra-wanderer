package netcode

import (
	"bytes"
	"context"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

type ActionHookRequest struct {
	Room       string
	Epoch      uint64
	Caller     RoomMember
	Tick       Tick
	IssuedTick Tick
	Sequence   uint64
	Kind       uint32
}

type ActionHookDecision uint8

const (
	ActionPassed ActionHookDecision = iota + 1
	ActionDenied
	ActionInvalidRewrite
	ActionPolicyUnavailable
)

type ActionHookResult struct {
	ActionHookRequest
	Decision        ActionHookDecision
	OriginalPayload []byte
	Payload         []byte // The bytes delivered to the world, if admitted.
	Code            wire.ResultCode
	Reply           []byte
}

const (
	actionObserverQueue   = 64
	actionObserverBudget  = 50 * time.Millisecond
	actionPolicyMaxBudget = 2 * time.Millisecond
)

type actionKey struct {
	actor    ActorID
	sequence uint64
}

type roomActionTick struct {
	parent  context.Context
	budget  context.Context
	cancel  context.CancelFunc
	audit   []recordedActionPolicy
	denied  []ActionHookResult
	pending map[actionKey]ActionHookResult
}

func (step *roomActionTick) stopPolicy() {
	if step.cancel != nil {
		step.cancel()
		step.cancel = nil
	}
}

func (r *Room) authorizeAction(step *roomActionTick, request ActionHookRequest, payload []byte,
	registration registeredAction) ([]byte, ActionHookDecision) {
	if step.budget == nil {
		// Bound all pre-filters combined, even when many actions arrive together.
		tickBudget := time.Second / time.Duration(r.config.TicksPerSecond) / 10
		step.budget, step.cancel = context.WithTimeout(step.parent, min(actionPolicyMaxBudget, tickBudget))
	}
	ctx := step.budget
	if ctx.Err() != nil || !r.actionPolicyBusy.CompareAndSwap(false, true) {
		return nil, ActionPolicyUnavailable
	}
	type policyResult struct {
		payload  []byte
		decision ActionHookDecision
	}
	done := make(chan policyResult, 1)
	go func() {
		completed := policyResult{decision: ActionPolicyUnavailable}
		defer func() {
			if recover() != nil {
				completed = policyResult{decision: ActionPolicyUnavailable}
			}
			r.actionPolicyBusy.Store(false)
			done <- completed
		}()
		value, allowed := registration.before(ctx, request, slices.Clone(payload))
		switch {
		case !allowed:
			completed.decision = ActionDenied
		case len(value) > MaxActionPayload:
			completed.decision = ActionInvalidRewrite
		default:
			completed = policyResult{slices.Clone(value), ActionPassed}
		}
	}()
	select {
	case outcome := <-done:
		if ctx.Err() == nil {
			if outcome.decision == ActionPassed && !bytes.Equal(outcome.payload, payload) &&
				!registration.accepts(request.Caller, outcome.payload) {
				return nil, ActionInvalidRewrite
			}
			return outcome.payload, outcome.decision
		}
	case <-ctx.Done():
	}
	return nil, ActionPolicyUnavailable
}

func (r *Room) filterAction(step *roomActionTick, request ActionHookRequest, payload []byte, registration registeredAction) ([]byte, bool) {
	result := ActionHookResult{ActionHookRequest: request, Decision: ActionPassed, OriginalPayload: payload, Payload: payload}
	if registration.before != nil {
		result.Payload, result.Decision = r.authorizeAction(step, request, payload, registration)
		if r.journal != nil {
			step.audit = append(step.audit, recordedActionPolicy{
				Actor: request.Caller.Actor, Sequence: request.Sequence, Kind: request.Kind,
				IssuedTick: request.IssuedTick, OriginalPayload: payload, Decision: result.Decision,
			})
		}
		if result.Decision != ActionPassed {
			result.Code = wire.ResultCode_RESULT_CODE_REJECTED
			step.denied = append(step.denied, result)
			return nil, false
		}
	}
	if registration.after != nil {
		step.trackObservation(result)
	}
	return result.Payload, true
}

func (step *roomActionTick) trackObservation(result ActionHookResult) {
	if step.pending == nil {
		step.pending = make(map[actionKey]ActionHookResult)
	}
	step.pending[actionKey{result.Caller.Actor, result.Sequence}] = result
}

func (r *Room) observeAction(ctx context.Context, result ActionHookResult) {
	if r.actions[result.Kind].after == nil {
		return
	}
	if r.actionObservations == nil {
		r.actionObservations = make(chan ActionHookResult, actionObserverQueue)
		var work context.Context
		work, r.stopActionObserver = context.WithCancel(ctx)
		go r.runActionObserver(work, r.actionObservations)
	}
	result.OriginalPayload = slices.Clone(result.OriginalPayload)
	result.Payload = slices.Clone(result.Payload)
	result.Reply = slices.Clone(result.Reply)
	select {
	case r.actionObservations <- result:
	default:
		r.actionObserverFailures.Add(1)
	}
}

func (r *Room) runActionObserver(ctx context.Context, queue <-chan ActionHookResult) {
	for ctx.Err() == nil {
		select {
		case result := <-queue:
			if ctx.Err() != nil {
				return
			}
			if !invokeActionObserver(ctx, r.actions[result.Kind].after, result) {
				r.actionObserverFailures.Add(1)
			}
		case <-ctx.Done():
			return
		}
	}
}

func invokeActionObserver(ctx context.Context, observe func(context.Context, ActionHookResult), result ActionHookResult) (ok bool) {
	work, cancel := context.WithTimeout(ctx, actionObserverBudget)
	defer cancel()
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	observe(work, result)
	return work.Err() == nil
}
