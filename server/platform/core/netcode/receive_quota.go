package netcode

import (
	"errors"
	"sync/atomic"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

const maxInboundPacketBytes = MaxTicketBytes + MaxRoomNameBytes + 128

// ReceiveQuotaConfig limits each connection's application messages before
// decoding. A new connection starts with one full burst.
type ReceiveQuotaConfig struct {
	MessagesPerSecond int `json:"messages_per_second"`
	BytesPerSecond    int `json:"bytes_per_second"`
	BurstMessages     int `json:"burst_messages"`
	BurstBytes        int `json:"burst_bytes"`
}

func (c ReceiveQuotaConfig) validate() error {
	if c.MessagesPerSecond < 1 || c.MessagesPerSecond > 65_536 ||
		c.BytesPerSecond < 1 || c.BytesPerSecond > 256<<20 ||
		c.BurstMessages < 1 || c.BurstMessages > 65_536 ||
		c.BurstBytes < maxInboundPacketBytes || c.BurstBytes > 256<<20 {
		return errors.New("invalid per-connection receive quota")
	}
	return nil
}

// A short burst of excess unreliable messages can be discarded safely. Revoke
// a noisy connection that keeps consuming the host's read budget.
const maxUnreliableDropsPerSecond = 32

type receiveAllowance struct {
	messages     float64
	bytes        float64
	refilledAt   time.Time
	dropWindowAt time.Time
	drops        int
}

func (a *receiveAllowance) replenish(now time.Time, config ReceiveQuotaConfig) {
	if a.refilledAt.IsZero() {
		a.refilledAt = now
		a.messages, a.bytes = float64(config.BurstMessages), float64(config.BurstBytes)
		return
	}
	if elapsed := now.Sub(a.refilledAt).Seconds(); elapsed > 0 {
		a.messages = min(float64(config.BurstMessages), a.messages+elapsed*float64(config.MessagesPerSecond))
		a.bytes = min(float64(config.BurstBytes), a.bytes+elapsed*float64(config.BytesPerSecond))
		a.refilledAt = now
	}
}

// ReceiveQuotaMetrics reports host-lifetime counts. A message can cross both
// limits, so the two limit-hit counters may include the same message.
type ReceiveQuotaMetrics struct {
	MessageLimitHits          uint64 `json:"message_limit_hits"`
	ByteLimitHits             uint64 `json:"byte_limit_hits"`
	UnreliableDrops           uint64 `json:"unreliable_drops"`
	ReliableCloses            uint64 `json:"reliable_closes"`
	SustainedUnreliableCloses uint64 `json:"sustained_unreliable_closes"`
}

type receiveQuotaCounters struct {
	messageLimitHits          atomic.Uint64
	byteLimitHits             atomic.Uint64
	unreliableDrops           atomic.Uint64
	reliableCloses            atomic.Uint64
	sustainedUnreliableCloses atomic.Uint64
}

func (s *Server) ReceiveQuotaMetrics() ReceiveQuotaMetrics {
	return ReceiveQuotaMetrics{
		MessageLimitHits:          s.receiveQuota.messageLimitHits.Load(),
		ByteLimitHits:             s.receiveQuota.byteLimitHits.Load(),
		UnreliableDrops:           s.receiveQuota.unreliableDrops.Load(),
		ReliableCloses:            s.receiveQuota.reliableCloses.Load(),
		SustainedUnreliableCloses: s.receiveQuota.sustainedUnreliableCloses.Load(),
	}
}

func (s *Server) acceptReceive(p *peer, event TransportEvent, now time.Time) bool {
	if p.stop.Load() || p.gone.Load() {
		return false
	}
	a := &p.receive
	a.replenish(now, s.config.ReceiveQuota)
	size := float64(len(event.Data))
	messageLimit, byteLimit := a.messages < 1, a.bytes < size
	if !messageLimit && !byteLimit {
		a.messages--
		a.bytes -= size
		return true
	}
	if messageLimit {
		s.receiveQuota.messageLimitHits.Add(1)
	}
	if byteLimit {
		s.receiveQuota.byteLimitHits.Add(1)
	}
	if !event.Unreliable {
		s.receiveQuota.reliableCloses.Add(1)
		p.fail(wire.FailureCode_FAILURE_CODE_OVERLOADED)
		return false
	}
	if a.dropWindowAt.IsZero() || now.Sub(a.dropWindowAt) >= time.Second {
		a.dropWindowAt, a.drops = now, 0
	}
	a.drops++
	if a.drops > maxUnreliableDropsPerSecond {
		s.receiveQuota.sustainedUnreliableCloses.Add(1)
		p.fail(wire.FailureCode_FAILURE_CODE_OVERLOADED)
	} else {
		s.receiveQuota.unreliableDrops.Add(1)
	}
	return false
}
