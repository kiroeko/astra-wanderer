package netcode

import (
	"math"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

func TestSeatInputsPreserveConsumptionAcrossRetries(t *testing.T) {
	var queue seatInputs
	batch := func(first uint64, values ...byte) *wire.InputBatch {
		b := &wire.InputBatch{FirstSequence: first}
		for _, value := range values {
			b.Samples = append(b.Samples, &wire.InputSample{ClientTick: uint64(value), Payload: []byte{value}})
		}
		return b
	}
	const ok = wire.FailureCode_FAILURE_CODE_UNSPECIFIED
	const invalid = wire.FailureCode_FAILURE_CODE_PROTOCOL
	if queue.enqueue(2, batch(2, 1), 3) != invalid || queue.enqueue(2, batch(1, 1, 2), 0) != invalid ||
		queue.enqueue(2, batch(1, 1, 2), 3) != ok || queue.enqueue(2, batch(2, 8, 3), 3) != ok {
		t.Fatal("invalid sequence or duplicate overlap handling")
	}
	if queue.enqueue(2, batch(4, 4), 3) != wire.FailureCode_FAILURE_CODE_OVERLOADED || queue.consumed != 0 {
		t.Fatal("queue overflow changed the consumption watermark")
	}
	check := func(inputs []StepInput, start uint64, count int) {
		t.Helper()
		if len(inputs) != count {
			t.Fatalf("got %d consumed frames, expected %d", len(inputs), count)
		}
		for i, input := range inputs {
			seq := start + uint64(i)
			if input.Actor != 2 || input.Sequence != seq || uint64(input.ClientTick) != seq ||
				len(input.Payload) != 1 || input.Payload[0] != byte(seq) {
				t.Fatalf("incorrect sample for sequence %d: %+v", seq, input)
			}
		}
	}
	check(queue.consume(nil, 2), 1, 2)
	queue.resume()
	if queue.received != 2 || queue.consumed != 2 || len(queue.consume(nil, 2)) != 0 {
		t.Fatal("resume retained samples past the consumption watermark")
	}
	if queue.enqueue(2, batch(2, 9, 3, 4), 3) != ok {
		t.Fatal("could not retry the unconsumed suffix across ring wrap")
	}
	check(queue.consume(nil, 2), 3, 2)
	if queue.enqueue(2, batch(1, 9), 3) != ok || len(queue.consume(nil, 2)) != 0 {
		t.Fatal("repeated sample consumed twice")
	}
	for _, broken := range []*wire.InputBatch{
		batch(5), batch(0, 0), batch(math.MaxUint64, 1, 2), batch(5, 1, 2, 3, 4, 5, 6, 7, 8, 9),
		{FirstSequence: 5, Samples: []*wire.InputSample{{ClientTick: 1 << 52}}},
		{FirstSequence: 5, Samples: []*wire.InputSample{{Payload: make([]byte, MaxInputPayload+1)}}},
	} {
		if queue.enqueue(2, broken, 3) != invalid || queue.received != 4 {
			t.Fatalf("malformed batch mutated queue: %+v", broken)
		}
	}
}
