package netcode

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// MaxRoomSignalBytes bounds both a server request and its reply.
const MaxRoomSignalBytes = 16 << 10

const maxQueuedSignals = 32

var (
	ErrInvalidSignal     = errors.New("invalid room signal")
	ErrSignalUnsupported = errors.New("room does not accept this signal")
	ErrSignalRejected    = errors.New("room rejected the signal")
)

// RoomSignal is a trusted request sampled into a single authoritative tick.
// Its payload belongs to the tick and is read-only during World.Step.
type RoomSignal struct {
	Name    string
	Payload []byte `json:",omitempty"`
}

// RoomSignalResult is the response to one RoomSignal. A world can reject a
// request and still return a bounded payload to the invoking service.
type RoomSignalResult struct {
	Payload  []byte `json:",omitempty"`
	Rejected bool   `json:",omitempty"`
}

type signalRequest struct {
	signal RoomSignal
	ctx    context.Context
	reply  chan RoomSignalResult
}

type signalQueue struct {
	names map[string]struct{} // Immutable after registration.

	mu      sync.Mutex
	pending []signalRequest
	closed  bool
}

func newSignalQueue(names []string) (*signalQueue, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if len(names) > maxQueuedSignals {
		return nil, fmt.Errorf("%w: too many signal names", ErrInvalidSignal)
	}
	queue := &signalQueue{names: make(map[string]struct{}, len(names))}
	for _, name := range names {
		if !validRecordName(name, MaxRoomNameBytes) {
			return nil, fmt.Errorf("%w: invalid signal name %q", ErrInvalidSignal, name)
		}
		if _, exists := queue.names[name]; exists {
			return nil, fmt.Errorf("%w: duplicate signal name %q", ErrInvalidSignal, name)
		}
		queue.names[name] = struct{}{}
	}
	return queue, nil
}

// Signal invokes a named handler through World.Step and returns its committed
// result. Cancellation before the tick takes the request prevents execution.
// Canceling after that point stops the wait; the tick may still commit.
// Call this from outside the room's tick owner and supply a request deadline.
func (r *Room) Signal(ctx context.Context, name string, payload []byte) ([]byte, error) {
	if !validRecordName(name, MaxRoomNameBytes) || len(payload) > MaxRoomSignalBytes {
		return nil, ErrInvalidSignal
	}
	if r.Closed() {
		return nil, ErrRoomClosed
	}
	if r.signals == nil {
		return nil, ErrSignalUnsupported
	}
	if _, registered := r.signals.names[name]; !registered {
		return nil, ErrSignalUnsupported
	}
	reply, err := r.signals.enqueue(ctx, name, payload)
	if err != nil {
		return nil, err
	}
	select {
	case result := <-reply:
		return resolveSignal(result)
	case <-ctx.Done():
		err = ctx.Err()
	case <-r.done:
		err = ErrRoomClosed
	}
	// A result already published takes precedence over a simultaneous deadline
	// or room close. A late result remains safe in the one-element reply buffer.
	select {
	case result := <-reply:
		return resolveSignal(result)
	default:
		return nil, err
	}
}

func resolveSignal(result RoomSignalResult) ([]byte, error) {
	if result.Rejected {
		return slices.Clone(result.Payload), ErrSignalRejected
	}
	return slices.Clone(result.Payload), nil
}

func (q *signalQueue) enqueue(ctx context.Context, name string, payload []byte) (<-chan RoomSignalResult, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return nil, ErrRoomClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(q.pending) >= maxQueuedSignals {
		return nil, ErrRoomBusy
	}
	reply := make(chan RoomSignalResult, 1)
	q.pending = append(q.pending, signalRequest{RoomSignal{name, slices.Clone(payload)}, ctx, reply})
	return reply, nil
}

func (q *signalQueue) take(input *TickInput) []signalRequest {
	q.mu.Lock()
	pending := q.pending
	q.pending = nil
	q.mu.Unlock()
	taken := pending[:0]
	for _, request := range pending {
		if request.ctx.Err() == nil {
			input.Signals = append(input.Signals, request.signal)
			taken = append(taken, request)
		}
	}
	clear(pending[len(taken):])
	return taken
}

func (q *signalQueue) close() {
	q.mu.Lock()
	q.closed, q.pending = true, nil
	q.mu.Unlock()
}

func validateRecordedSignals(signals []RoomSignal) error {
	if len(signals) > maxQueuedSignals {
		return ErrInvalidSignal
	}
	for _, signal := range signals {
		if !validRecordName(signal.Name, MaxRoomNameBytes) || len(signal.Payload) > MaxRoomSignalBytes {
			return ErrInvalidSignal
		}
	}
	return nil
}
