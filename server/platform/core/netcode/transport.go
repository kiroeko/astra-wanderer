package netcode

import (
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

type Connection uint32
type EventKind uint32

const (
	Connected EventKind = iota + 1
	Disconnected
	Message
)

type TransportEvent struct {
	Kind       EventKind
	Connection Connection
	Data       []byte
	Reason     int32
	// Unreliable is only set on messages known to permit dropping. A transport
	// that does not report delivery class leaves this false.
	Unreliable bool
}

type Delivery bool

const (
	Unreliable Delivery = false
	Reliable   Delivery = true
)

// Transport is serviced by the server's network loop. Read data stays valid
// until the next Read. Send consumes or copies data before returning. False
// with no error means the transport is congested.
type Transport interface {
	Pump() error
	Read() (TransportEvent, bool, error)
	Send(Connection, []byte, Delivery) (bool, error)
	Disconnect(Connection, bool)
	Close() error
}

type datagram struct{ data []byte }

type peer struct {
	id               Connection
	stop             atomic.Bool
	gone             atomic.Bool
	joined           atomic.Bool
	traceActor       atomic.Uint32 // Set by the room only with tracing enabled.
	waiting          atomic.Int32
	reliable         chan []byte
	pages            chan []byte
	snapshot         atomic.Pointer[snapshotBatch]
	pong             atomic.Pointer[datagram]
	unreliableEvents atomic.Pointer[datagram]
	recordProjection atomic.Pointer[datagram]

	// The network loop owns these fields.
	room         *Room
	staged       []byte
	stagedPage   []byte
	sentControl  bool
	joinDeadline time.Time
	receive      receiveAllowance
}

func newPeer(id Connection, queueSize int) *peer {
	return &peer{id: id, reliable: make(chan []byte, queueSize), pages: make(chan []byte, recordBurst)}
}

func (p *peer) queuedReliable() int { return len(p.reliable) + len(p.pages) }

func packetBytes(packet *wire.Packet) []byte {
	data, err := proto.Marshal(packet)
	if err != nil || len(data) == 0 || len(data) > MaxPacketBytes {
		// These messages are constructed and size-bounded by the library.
		panic("invalid outbound Astra packet")
	}
	return data
}

func (p *peer) sendReliable(data []byte) bool {
	if p.stop.Load() || p.gone.Load() {
		return false
	}
	if p.queuedReliable() >= cap(p.reliable) {
		p.gone.Store(true)
		return false
	}
	select {
	case p.reliable <- data:
		return true
	default:
		p.gone.Store(true)
		return false
	}
}

func (p *peer) fail(code wire.FailureCode) {
	p.failWithReason(code, "")
}

func (p *peer) failWithReason(code wire.FailureCode, reason string) {
	p.sendReliable(packetBytes(&wire.Packet{Body: &wire.Packet_Failure{Failure: &wire.Failure{Code: code, Reason: reason}}}))
	p.stop.Store(true)
}
