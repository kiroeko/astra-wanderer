package netcode

import (
	"bytes"
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

func sendHookAction(t *testing.T, room *Room, player *peer, sequence uint64, kind uint32, payload byte) {
	t.Helper()
	enqueue(t, room, player, "", &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: room.epoch, Sequence: sequence, Kind: kind, IssuedTick: uint64(room.tick + 1), Payload: []byte{payload},
	}}})
	advanceTest(t, room, 1)
}

func expectHookReceipt(t *testing.T, peer *peer, sequence uint64, code wire.ResultCode, payload []byte) {
	t.Helper()
	result := recvTest(t, peer).GetResult()
	if result.GetSequence() != sequence || result.GetCode() != code || !bytes.Equal(result.GetPayload(), payload) {
		t.Fatalf("sequence %d want %v %v, received %v", sequence, code, payload, result)
	}
}

func TestRoomActionHooksObserveAndReplayCommittedDecisions(t *testing.T) {
	var journal bytes.Buffer
	calls := atomic.Int32{}
	observed := make(chan ActionHookResult, 3)
	config := DefaultRoomConfig()
	room, err := newRoom("hook-test", RoomOptions{Config: config, NewWorld: makeActionResponseWorld, Record: &journal, Ruleset: "hook/v1",
		Actions: []ActionRegistration{{Kind: 7, PayloadBytes: []int{1}, Validate: func(caller RoomMember, payload []byte) bool {
			return caller.Principal == "allowed" && payload[0] <= 10
		}, Before: func(_ context.Context, _ ActionHookRequest, payload []byte) ([]byte, bool) {
			calls.Add(1)
			switch payload[0] {
			case 2:
				return nil, false
			case 3:
				return []byte{11}, true
			}
			payload[0] = 9
			return payload, true
		}, After: func(_ context.Context, result ActionHookResult) {
			observed <- result
		}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if !room.Closed() {
			room.finish(nil)
		}
	}()
	player, welcome := joinTest(t, room, 1, "allowed", nil)
	sendHookAction(t, room, player, 1, 7, 4)
	expectHookReceipt(t, player, 1, wire.ResultCode_RESULT_CODE_APPLIED, []byte{1, 9})
	sendHookAction(t, room, player, 2, 7, 2)
	expectHookReceipt(t, player, 2, wire.ResultCode_RESULT_CODE_REJECTED, nil)
	sendHookAction(t, room, player, 3, 7, 3)
	expectHookReceipt(t, player, 3, wire.ResultCode_RESULT_CODE_REJECTED, nil)
	for i, decision := range []ActionHookDecision{ActionPassed, ActionDenied, ActionInvalidRewrite} {
		select {
		case result := <-observed:
			if result.Caller.Principal != "allowed" || result.Caller.Actor != ActorID(welcome.ActorId) ||
				result.Caller.LinkVersion != 1 || result.Sequence != uint64(i+1) || result.Kind != 7 || result.Decision != decision {
				t.Fatalf("wrong post-commit observation: %+v", result)
			}
			if i == 0 && (!bytes.Equal(result.OriginalPayload, []byte{4}) || !bytes.Equal(result.Payload, []byte{9}) ||
				!bytes.Equal(result.Reply, []byte{1, 9}) || result.Code != wire.ResultCode_RESULT_CODE_APPLIED) {
				t.Fatalf("rewrite and reply were not isolated: %+v", result)
			}
			// Observers own these bytes. Writes cannot change the cached receipt or journal.
			result.OriginalPayload[0] = 99
			if len(result.Payload) != 0 {
				result.Payload[0] = 98
			}
			if len(result.Reply) != 0 {
				result.Reply[0] = 97
			}
		case <-time.After(time.Second):
			t.Fatal("committed result missed the observer")
		}
	}
	player.gone.Store(true)
	resumed, _ := joinTest(t, room, 2, "", welcome.ResumeToken)
	sendHookAction(t, room, resumed, 1, 7, 1)
	expectHookReceipt(t, resumed, 1, wire.ResultCode_RESULT_CODE_APPLIED, []byte{1, 9})
	sendHookAction(t, room, resumed, 2, 7, 1)
	expectHookReceipt(t, resumed, 2, wire.ResultCode_RESULT_CODE_REJECTED, nil)
	if calls.Load() != 3 {
		t.Fatalf("resumed retries ran the policy again: %d calls", calls.Load())
	}
	room.finish(nil)
	if _, err := Replay(bytes.NewReader(journal.Bytes()), makeActionResponseWorld, nil); err != nil {
		t.Fatalf("recorded decision failed deterministic replay: %v", err)
	}
	lines := bytes.Split(journal.Bytes(), []byte{'\n'})
	for i := range lines[1:] {
		var record journalRecord
		if len(lines[i+1]) == 0 {
			continue
		}
		if err := json.Unmarshal(lines[i+1], &record); err != nil {
			t.Fatal(err)
		}
		if len(record.ActionPolicies) == 0 {
			continue
		}
		if record.ActionPolicies[0].OriginalPayload[0] != 4 || record.Input.Commands[0].Payload[0] != 9 {
			t.Fatalf("incorrect original and final payloads: %+v", record)
		}
		record.ActionPolicies[0].OriginalPayload[0] = 10
		lines[i+1], err = json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Replay(bytes.NewReader(bytes.Join(lines, []byte{'\n'})), makeActionResponseWorld, nil); err == nil {
			t.Fatal("edited raw policy payload passed verification")
		}
		return
	}
	t.Fatal("recorded action policy decision was missing")
}

func TestRoomActionHookTimeoutDoesNotHoldRoomOrCommitLateResult(t *testing.T) {
	proceed := make(chan struct{})
	entered := make(chan struct{}, 2)
	contexts := make(chan context.Context, 1)
	observed := make(chan ActionHookResult, 2)
	config := DefaultRoomConfig()
	room, err := newRoom("hook-timeout", RoomOptions{Config: config, NewWorld: makeActionResponseWorld,
		Actions: []ActionRegistration{
			{Kind: 7, PayloadBytes: []int{1}, Before: func(ctx context.Context, _ ActionHookRequest, _ []byte) ([]byte, bool) {
				entered <- struct{}{}
				contexts <- ctx
				<-proceed
				return []byte{9}, true
			}, After: func(_ context.Context, result ActionHookResult) { observed <- result }},
			{Kind: 8, PayloadBytes: []int{1}},
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer close(proceed)
	defer room.finish(nil)
	player, _ := joinTest(t, room, 1, "allowed", nil)
	sendHookAction(t, room, player, 1, 7, 1)
	expectHookReceipt(t, player, 1, wire.ResultCode_RESULT_CODE_REJECTED, nil)
	select {
	case work := <-contexts:
		if work.Err() != context.DeadlineExceeded {
			t.Fatalf("pending hook kept a live deadline: %v", work.Err())
		}
	case <-time.After(time.Second):
		t.Fatal("fixture hook did not start")
	}
	sendHookAction(t, room, player, 2, 7, 1)
	expectHookReceipt(t, player, 2, wire.ResultCode_RESULT_CODE_REJECTED, nil)
	sendHookAction(t, room, player, 3, 8, 5)
	expectHookReceipt(t, player, 3, wire.ResultCode_RESULT_CODE_APPLIED, []byte{1, 5})
	for _, sequence := range []uint64{1, 2} {
		select {
		case result := <-observed:
			if result.Sequence != sequence || result.Decision != ActionPolicyUnavailable || len(result.Payload) != 0 {
				t.Fatalf("timeout observation: %+v", result)
			}
		case <-time.After(time.Second):
			t.Fatal("timed-out action receipt was not observed")
		}
	}
	if len(entered) != 1 || room.world.(*actionResponseWorld).calls != 1 {
		t.Fatal("blocked policy opened an additional worker or reached simulation")
	}
}
