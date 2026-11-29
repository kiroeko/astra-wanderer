package netcode

import (
	"errors"
	"sync/atomic"
	"time"
)

const (
	nativeSendBufferBytes = 256 << 10
	laneSampleInterval    = 10 * time.Millisecond
	// A full snapshot can have up to five fragment envelopes.
	maxSnapshotBatchCharge = MaxPacketBytes + 5*64
	// A reliable state head can be either a record page or its dependent events.
	maxStateMessageCharge = max(recordPacketBytes, maxRecordEventPacketBytes)
)

// SendBudgetConfig budgets accepted application bytes per connection. Native
// queue limits count bytes waiting to send, including queued retransmissions.
type SendBudgetConfig struct {
	StateBytesPerSecond       int `json:"state_bytes_per_second"`
	StateBurstBytes           int `json:"state_burst_bytes"`
	RealtimeBytesPerSecond    int `json:"realtime_bytes_per_second"`
	RealtimeBurstBytes        int `json:"realtime_burst_bytes"`
	NativeStatePendingBytes   int `json:"native_state_pending_bytes"`
	NativeControlReserveBytes int `json:"native_control_reserve_bytes"`
}

func DefaultSendBudgetConfig() SendBudgetConfig {
	return SendBudgetConfig{
		StateBytesPerSecond: 256 << 10, StateBurstBytes: 48 << 10,
		RealtimeBytesPerSecond: 256 << 10, RealtimeBurstBytes: 80 << 10,
		NativeStatePendingBytes: 64 << 10, NativeControlReserveBytes: MaxPacketBytes,
	}
}

func (c SendBudgetConfig) enabled() bool { return c != (SendBudgetConfig{}) }

func (c SendBudgetConfig) validate() error {
	if !c.enabled() {
		return nil
	}
	if c.StateBytesPerSecond < 1 || c.StateBytesPerSecond > 64<<20 ||
		c.RealtimeBytesPerSecond < 1 || c.RealtimeBytesPerSecond > 64<<20 ||
		c.StateBurstBytes < maxStateMessageCharge || c.StateBurstBytes > nativeSendBufferBytes ||
		c.RealtimeBurstBytes < maxSnapshotBatchCharge || c.RealtimeBurstBytes > nativeSendBufferBytes ||
		c.NativeControlReserveBytes < MaxPacketBytes || c.NativeControlReserveBytes > nativeSendBufferBytes-maxSnapshotBatchCharge ||
		c.NativeStatePendingBytes < maxStateMessageCharge ||
		c.NativeStatePendingBytes > nativeSendBufferBytes-c.NativeControlReserveBytes {
		return errors.New("invalid send budget rates, bursts or native queue headroom")
	}
	return nil
}

type sendAllowance struct {
	refilled time.Time
	state    float64
	realtime float64
	sampled  time.Time
	sampleOK bool
	native   [2]LaneQueueStatus
}

func (a *sendAllowance) refill(now time.Time, c SendBudgetConfig) {
	if a.refilled.IsZero() {
		a.state, a.realtime = float64(c.StateBurstBytes), float64(c.RealtimeBurstBytes)
	} else if elapsed := now.Sub(a.refilled).Seconds(); elapsed > 0 {
		a.state = min(float64(c.StateBurstBytes), a.state+elapsed*float64(c.StateBytesPerSecond))
		a.realtime = min(float64(c.RealtimeBurstBytes), a.realtime+elapsed*float64(c.RealtimeBytesPerSecond))
	} else {
		return
	}
	a.refilled = now
}

func (q LaneQueueStatus) pending() int { return q.PendingReliable + q.PendingUnreliable }

func (s *Server) nativeSendRoom(p *peer, now time.Time, lane uint8, bytes int) bool {
	if !p.splitLanes {
		return true
	}
	a := &p.send
	if a.sampled.IsZero() || now.Sub(a.sampled) >= laneSampleInterval {
		queue, available, err := s.lanes.LaneStatus(p.id)
		a.sampled, a.sampleOK = now, available && err == nil
		if a.sampleOK {
			a.native = queue
			updateSendPeak(&s.sendMetrics.nativeStatePendingPeak, uint64(queue[StateLane].pending()))
			updateSendPeak(&s.sendMetrics.nativeControlPendingPeak, uint64(queue[ControlLane].pending()))
			if queue[StateLane].QueueTime >= 0 {
				updateSendPeak(&s.sendMetrics.nativeStateQueueMicrosPeak, uint64(queue[StateLane].QueueTime.Microseconds()))
			}
		}
	}
	cfg := s.config.SendBudget
	return a.sampleOK &&
		a.native[ControlLane].pending()+a.native[StateLane].pending()+bytes <= nativeSendBufferBytes-cfg.NativeControlReserveBytes &&
		(lane != StateLane || a.native[StateLane].pending()+bytes <= cfg.NativeStatePendingBytes)
}

func (a *sendAllowance) accepted(lane uint8, delivery Delivery, bytes int) {
	if delivery == Reliable {
		a.native[lane].PendingReliable += bytes
	} else {
		a.native[lane].PendingUnreliable += bytes
	}
}

type sendCounters struct {
	controlBytes, stateBytes, realtimeBytes           atomic.Uint64
	stateBudgetWaits, nativeStateWaits, realtimeSkips atomic.Uint64
	nativeRefusals, welcomeAcks, welcomeAckTimeouts   atomic.Uint64
	nativeStatePendingPeak, nativeControlPendingPeak  atomic.Uint64
	nativeStateQueueMicrosPeak                        atomic.Uint64
}

// SendMetrics holds host-lifetime sums and sample peaks. Payload bytes exclude
// UDP overhead and GNS retransmissions.
type SendMetrics struct {
	ControlBytes               uint64 `json:"control_bytes"`
	StateBytes                 uint64 `json:"state_bytes"`
	RealtimeBytes              uint64 `json:"realtime_bytes"`
	StateBudgetWaits           uint64 `json:"state_budget_waits"`
	NativeStateWaits           uint64 `json:"native_state_waits"`
	RealtimeSkips              uint64 `json:"realtime_skips"`
	NativeRefusals             uint64 `json:"native_refusals"`
	WelcomeAcks                uint64 `json:"welcome_acks"`
	WelcomeAckTimeouts         uint64 `json:"welcome_ack_timeouts"`
	NativeStatePendingPeak     uint64 `json:"native_state_pending_peak_bytes"`
	NativeControlPendingPeak   uint64 `json:"native_control_pending_peak_bytes"`
	NativeStateQueueMicrosPeak uint64 `json:"native_state_queue_peak_microseconds"`
}

func (s *Server) SendMetrics() SendMetrics {
	c := &s.sendMetrics
	return SendMetrics{
		ControlBytes: c.controlBytes.Load(), StateBytes: c.stateBytes.Load(), RealtimeBytes: c.realtimeBytes.Load(),
		StateBudgetWaits: c.stateBudgetWaits.Load(), NativeStateWaits: c.nativeStateWaits.Load(), RealtimeSkips: c.realtimeSkips.Load(),
		NativeRefusals: c.nativeRefusals.Load(), WelcomeAcks: c.welcomeAcks.Load(), WelcomeAckTimeouts: c.welcomeAckTimeouts.Load(),
		NativeStatePendingPeak: c.nativeStatePendingPeak.Load(), NativeControlPendingPeak: c.nativeControlPendingPeak.Load(),
		NativeStateQueueMicrosPeak: c.nativeStateQueueMicrosPeak.Load(),
	}
}

func updateSendPeak(peak *atomic.Uint64, value uint64) {
	for old := peak.Load(); value > old && !peak.CompareAndSwap(old, value); old = peak.Load() {
	}
}
