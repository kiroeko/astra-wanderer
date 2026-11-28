package netcode

import (
	"math"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

const (
	MaxInputPayload = 256
	MaxInputBatch   = 8
)

// Owned by the room's tick loop. The ring contains (consumed, received].
type seatInputs struct {
	ring               []StepInput
	consumed, received uint64
}

func (q *seatInputs) enqueue(actor ActorID, batch *wire.InputBatch, capacity int) wire.FailureCode {
	count := len(batch.Samples)
	first := batch.FirstSequence
	if capacity == 0 || count == 0 || count > MaxInputBatch || first == 0 ||
		uint64(count-1) > math.MaxUint64-first || first > q.received && first-q.received > 1 {
		return wire.FailureCode_FAILURE_CODE_PROTOCOL
	}
	for _, sample := range batch.Samples {
		if sample == nil || sample.ClientTick >= 1<<52 || len(sample.Payload) > MaxInputPayload {
			return wire.FailureCode_FAILURE_CODE_PROTOCOL
		}
	}
	last := first + uint64(count-1)
	if last <= q.received {
		return wire.FailureCode_FAILURE_CODE_UNSPECIFIED
	}
	if last-q.consumed > uint64(capacity) {
		return wire.FailureCode_FAILURE_CODE_OVERLOADED
	}
	if q.ring == nil {
		q.ring = make([]StepInput, capacity)
	}
	for i, sample := range batch.Samples {
		seq := first + uint64(i)
		if seq > q.received {
			q.ring[seq%uint64(capacity)] = StepInput{Actor: actor, Sequence: seq, ClientTick: Tick(sample.ClientTick), Payload: sample.Payload}
		}
	}
	q.received = last
	return wire.FailureCode_FAILURE_CODE_UNSPECIFIED
}

func (q *seatInputs) consume(dst []StepInput, limit int) []StepInput {
	for i := 0; i < limit && q.consumed < q.received; i++ {
		q.consumed++
		slot := q.consumed % uint64(len(q.ring))
		dst = append(dst, q.ring[slot])
		q.ring[slot] = StepInput{}
	}
	return dst
}

func (q *seatInputs) resume() {
	clear(q.ring)
	q.received = q.consumed
}
