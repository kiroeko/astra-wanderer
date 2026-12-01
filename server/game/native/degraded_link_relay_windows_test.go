//go:build windows && amd64

package native

import (
	"bytes"
	"container/heap"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type degradedLinkMode uint64

const (
	degradedLinkClean degradedLinkMode = iota
	degradedLinkImpaired
	degradedLinkBlackout
)

const (
	degradedLinkModeMask       = 3
	degradedLinkPollInterval   = 4 * time.Millisecond
	degradedLinkWriteTimeout   = 100 * time.Millisecond
	degradedLinkMaxPackets     = 256
	degradedLinkMaxBytes       = 1 << 20
	degradedLinkMaxPeerChanges = 16
	// Covers the client's idle detector plus its full reconnect budget.
	degradedLinkRebindTime     = 16 * time.Second
)

type degradedLinkStats struct {
	UplinkPackets                   uint64
	UplinkBytes                     uint64
	DownlinkPackets                 uint64
	DownlinkBytes                   uint64
	ImpairedInputPackets            uint64
	ImpairedInputBytes              uint64
	ImpairedDroppedPackets          uint64
	ImpairedDroppedBytes            uint64
	ImpairedDelayedDeliveredPackets uint64
	ImpairedDelayedDeliveredBytes   uint64
	ImpairedReorderedPackets        uint64
	BlackoutDroppedPackets          uint64
	BlackoutDroppedBytes            uint64
	SizeFilteredPackets             uint64
	SizeFilteredBytes               uint64
	QueueHighWater                  uint64
	QueueOverflowPackets            uint64
	QueueOverflowBytes              uint64
	StaleDroppedPackets             uint64
	StaleDroppedBytes               uint64
	PeerChanges                     uint64
	RejectedPeerPackets             uint64
}

// degradedLink applies faults to raw UDP arriving from the test server. The
// separate healthy seat dials that server directly and never visits this socket.
type degradedLink struct {
	conn      *net.UDPConn
	address   netip.AddrPort
	target    netip.AddrPort
	mode      atomic.Uint64 // Low bits are the mode, high bits are the blackout generation.
	wideLoss  atomic.Int32  // Nonzero threshold drops the next sufficiently large server data datagram.
	done      chan struct{}
	closeOnce sync.Once
	mu        sync.Mutex
	stats     degradedLinkStats
	err       error
}

func newDegradedLink(t *testing.T, target netip.AddrPort) *degradedLink {
	t.Helper()
	loopback := netip.MustParseAddr("127.0.0.1")
	if target.Addr() != loopback || target.Port() == 0 {
		t.Fatalf("degraded link requires an IPv4 localhost target, got %v", target)
	}
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(loopback, 0)))
	if err != nil {
		t.Fatal(err)
	}
	link := &degradedLink{conn: conn, address: conn.LocalAddr().(*net.UDPAddr).AddrPort(), target: target, done: make(chan struct{})}
	go link.run()
	t.Cleanup(func() { _ = link.Close() })
	return link
}

func (l *degradedLink) Address() string { return l.address.String() }

// DropNextWideData injects one loss based on the public UDP packet type and size.
func (l *degradedLink) DropNextWideData(minBytes int32) {
	l.wideLoss.Store(minBytes)
}

func (l *degradedLink) SetMode(mode degradedLinkMode) {
	for {
		previous := l.mode.Load()
		if degradedLinkMode(previous&degradedLinkModeMask) == mode {
			return
		}
		next := previous&^degradedLinkModeMask | uint64(mode)
		if mode == degradedLinkBlackout {
			next += degradedLinkModeMask + 1
		}
		if l.mode.CompareAndSwap(previous, next) {
			return
		}
	}
}

func (l *degradedLink) Stats() degradedLinkStats {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stats
}

func (l *degradedLink) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

func (l *degradedLink) Close() error {
	l.closeOnce.Do(func() {
		err := l.conn.Close()
		<-l.done
		if err != nil && !errors.Is(err, net.ErrClosed) {
			l.mu.Lock()
			l.err = errors.Join(l.err, err)
			l.mu.Unlock()
		}
	})
	return l.Err()
}

type degradedLinkState struct {
	peer               netip.AddrPort
	retired            map[netip.AddrPort]bool
	rebindUntil        time.Time
	blackoutGeneration uint64
	downlinkSequence   uint64
	latestDelivered    uint64
	pendingBytes       int
	pending            degradedDatagrams
	stats              degradedLinkStats
}

func (l *degradedLink) run() {
	defer close(l.done)
	state := degradedLinkState{retired: make(map[netip.AddrPort]bool)}
	err := l.relay(&state)
	l.mu.Lock()
	l.stats = state.stats
	if err != nil && !errors.Is(err, net.ErrClosed) {
		l.err = err
	}
	l.mu.Unlock()
}

func (l *degradedLink) relay(state *degradedLinkState) error {
	buf := make([]byte, 65507) // Maximum IPv4 UDP payload.
	for {
		if err := l.flushDue(state); err != nil {
			return err
		}
		l.mu.Lock()
		l.stats = state.stats
		l.mu.Unlock()
		deadline := time.Now().Add(degradedLinkPollInterval)
		if len(state.pending) > 0 && state.pending[0].due.Before(deadline) {
			deadline = state.pending[0].due
		}
		if err := l.conn.SetReadDeadline(deadline); err != nil {
			return err
		}
		n, source, err := l.conn.ReadFromUDPAddrPort(buf)
		if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, syscall.WSAECONNRESET) {
			// Windows can surface an ICMP port-unreachable from a closed peer on the next read.
			continue
		}
		if err != nil {
			return err
		}
		now := time.Now()
		mode := l.syncMode(state, now)
		if source == l.target {
			if err := l.receiveDownlink(state, now, mode, buf[:n]); err != nil {
				return err
			}
		} else if err := l.receiveUplink(state, source, now, buf[:n]); err != nil {
			return err
		}
	}
}

func (l *degradedLink) syncMode(state *degradedLinkState, now time.Time) degradedLinkMode {
	raw := l.mode.Load()
	generation := raw &^ degradedLinkModeMask
	if generation != state.blackoutGeneration {
		state.blackoutGeneration = generation
		state.rebindUntil = now.Add(degradedLinkRebindTime)
		state.discardPending()
	}
	return degradedLinkMode(raw & degradedLinkModeMask)
}

func (l *degradedLink) receiveUplink(state *degradedLinkState, source netip.AddrPort, now time.Time, data []byte) error {
	if source != state.peer {
		if source.Addr() != l.address.Addr() || !degradedLinkChallenge(data) || state.retired[source] ||
			state.peer.IsValid() && (!now.Before(state.rebindUntil) || len(state.retired) >= degradedLinkMaxPeerChanges) {
			state.stats.RejectedPeerPackets++
			return nil
		}
		if state.peer.IsValid() {
			state.retired[state.peer] = true
			state.stats.PeerChanges++
			state.discardPending()
		}
		state.peer = source
	}
	sent, err := l.send(data, l.target)
	if sent {
		state.stats.UplinkPackets++
		state.stats.UplinkBytes += uint64(len(data))
	}
	return err
}

// Only a GNS padded challenge can bind an unknown localhost endpoint. The
// pinned GNS UDP header has a one-byte message ID followed by a little-endian
// body length; ChallengeRequest is 32 and the minimum padded packet is 512 B.
// The relay never reads encrypted traffic or any Astra application messages.
func degradedLinkChallenge(data []byte) bool {
	if len(data) < 512 || data[0] != 32 {
		return false
	}
	length := int(binary.LittleEndian.Uint16(data[1:3]))
	return length > 0 && length <= len(data)-3
}

func (l *degradedLink) receiveDownlink(state *degradedLinkState, now time.Time, mode degradedLinkMode, data []byte) error {
	if !state.peer.IsValid() {
		return nil
	}
	state.downlinkSequence++
	size := uint64(len(data))
	threshold := l.wideLoss.Load()
	if threshold > 0 && len(data) >= int(threshold) && data[0]&0x80 != 0 && l.wideLoss.CompareAndSwap(threshold, 0) {
		state.stats.SizeFilteredPackets++
		state.stats.SizeFilteredBytes += size
		return nil
	}
	switch mode {
	case degradedLinkBlackout:
		state.stats.BlackoutDroppedPackets++
		state.stats.BlackoutDroppedBytes += size
	case degradedLinkImpaired:
		state.stats.ImpairedInputPackets++
		state.stats.ImpairedInputBytes += size
		number := state.stats.ImpairedInputPackets
		if number%5 == 0 {
			state.stats.ImpairedDroppedPackets++
			state.stats.ImpairedDroppedBytes += size
			return nil
		}
		if len(state.pending) == degradedLinkMaxPackets || len(data) > degradedLinkMaxBytes-state.pendingBytes {
			state.stats.QueueOverflowPackets++
			state.stats.QueueOverflowBytes += size
			return nil
		}
		// 35 ms base latency with deterministic jitter (+0,+15,-15,+5,-5)
		// and 85 ms extra on numbers 1, 10, 19, ... when they are not dropped.
		jitter := [...]time.Duration{0, 15 * time.Millisecond, -15 * time.Millisecond, 5 * time.Millisecond, -5 * time.Millisecond}
		delay := 35*time.Millisecond + jitter[(number-1)%uint64(len(jitter))]
		if number%9 == 1 {
			delay += 85 * time.Millisecond
		}
		heap.Push(&state.pending, degradedDatagram{due: now.Add(delay), sequence: state.downlinkSequence, data: bytes.Clone(data)})
		state.pendingBytes += len(data)
		state.stats.QueueHighWater = max(state.stats.QueueHighWater, uint64(len(state.pending)))
	default:
		return l.sendDownlink(state, state.downlinkSequence, data, false)
	}
	return nil
}

func (l *degradedLink) flushDue(state *degradedLinkState) error {
	for {
		now := time.Now()
		l.syncMode(state, now)
		if len(state.pending) == 0 || state.pending[0].due.After(now) {
			return nil
		}
		item := heap.Pop(&state.pending).(degradedDatagram)
		state.pendingBytes -= len(item.data)
		if err := l.sendDownlink(state, item.sequence, item.data, true); err != nil {
			return err
		}
	}
}

func (l *degradedLink) sendDownlink(state *degradedLinkState, sequence uint64, data []byte, delayed bool) error {
	sent, err := l.send(data, state.peer)
	if !sent {
		return err
	}
	size := uint64(len(data))
	state.stats.DownlinkPackets++
	state.stats.DownlinkBytes += size
	if delayed {
		state.stats.ImpairedDelayedDeliveredPackets++
		state.stats.ImpairedDelayedDeliveredBytes += size
		if sequence < state.latestDelivered {
			state.stats.ImpairedReorderedPackets++
		}
	}
	state.latestDelivered = max(state.latestDelivered, sequence)
	return nil
}

func (l *degradedLink) send(data []byte, to netip.AddrPort) (bool, error) {
	if err := l.conn.SetWriteDeadline(time.Now().Add(degradedLinkWriteTimeout)); err != nil {
		return false, err
	}
	_, err := l.conn.WriteToUDPAddrPort(data, to)
	if errors.Is(err, syscall.WSAECONNRESET) {
		return false, nil
	}
	return err == nil, err
}

func (s *degradedLinkState) discardPending() {
	s.stats.StaleDroppedPackets += uint64(len(s.pending))
	s.stats.StaleDroppedBytes += uint64(s.pendingBytes)
	clear(s.pending)
	s.pending = s.pending[:0]
	s.pendingBytes = 0
}

type degradedDatagram struct {
	due      time.Time
	sequence uint64
	data     []byte
}

type degradedDatagrams []degradedDatagram

func (p degradedDatagrams) Len() int { return len(p) }
func (p degradedDatagrams) Less(i, j int) bool {
	if p[i].due.Equal(p[j].due) {
		return p[i].sequence < p[j].sequence
	}
	return p[i].due.Before(p[j].due)
}
func (p degradedDatagrams) Swap(i, j int) { p[i], p[j] = p[j], p[i] }
func (p *degradedDatagrams) Push(value any) {
	*p = append(*p, value.(degradedDatagram))
}
func (p *degradedDatagrams) Pop() any {
	last := len(*p) - 1
	value := (*p)[last]
	(*p)[last] = degradedDatagram{}
	*p = (*p)[:last]
	return value
}

func TestDegradedLinkRelayOnlyShapesDownlink(t *testing.T) {
	loopback := netip.MustParseAddrPort("127.0.0.1:0")
	listen := func() *net.UDPConn {
		t.Helper()
		conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(loopback))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	server, first, replacement, stranger := listen(), listen(), listen(), listen()
	link := newDegradedLink(t, server.LocalAddr().(*net.UDPAddr).AddrPort())
	write := func(conn *net.UDPConn, data []byte) {
		t.Helper()
		if _, err := conn.WriteToUDPAddrPort(data, link.address); err != nil {
			t.Fatal(err)
		}
	}
	read := func(conn *net.UDPConn) []byte {
		t.Helper()
		if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var data [512]byte
		n, source, err := conn.ReadFromUDPAddrPort(data[:])
		if err != nil || source != link.address {
			t.Fatalf("read UDP from relay: source=%v, error=%v", source, err)
		}
		return data[:n]
	}
	wait := func(description string, done func(degradedLinkStats) bool) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); !done(link.Stats()); {
			if err := link.Err(); err != nil || time.Now().After(deadline) {
				t.Fatalf("waiting for %s: %+v (%v)", description, link.Stats(), err)
			}
			time.Sleep(time.Millisecond)
		}
	}
	challenge := make([]byte, 512)
	copy(challenge, []byte{32, 5, 0, 0x0d, 1, 0, 0, 0})
	write(first, challenge)
	if got := read(server); !bytes.Equal(got, challenge) {
		t.Fatal("initial challenge changed in transit")
	}
	write(stranger, challenge)
	wait("rejecting a second source in clean mode", func(s degradedLinkStats) bool { return s.RejectedPeerPackets == 1 })
	write(server, []byte{0})
	if got := read(first); !bytes.Equal(got, []byte{0}) {
		t.Fatalf("unexpected clean downlink %v", got)
	}

	link.SetMode(degradedLinkImpaired)
	write(first, []byte{50})
	if got := read(server); !bytes.Equal(got, []byte{50}) {
		t.Fatalf("impaired downlink changed the uplink %v", got)
	}
	for i := byte(1); i <= 12; i++ {
		write(server, []byte{i})
	}
	var seen [13]bool
	for index := range 10 {
		got := read(first)
		if len(got) != 1 || got[0] == 0 || got[0] > 12 || got[0]%5 == 0 || seen[got[0]] || index == 0 && got[0] == 1 {
			t.Fatalf("wrong delivered subset or no reordering at index %d: %v", index, got)
		}
		seen[got[0]] = true
	}
	wait("impaired send counters", func(s degradedLinkStats) bool { return s.ImpairedDelayedDeliveredPackets == 10 })
	stats := link.Stats()
	if stats.ImpairedInputPackets != 12 || stats.ImpairedDroppedPackets != 2 || stats.ImpairedReorderedPackets == 0 ||
		stats.ImpairedInputBytes != 12 || stats.ImpairedDroppedBytes != 2 || stats.ImpairedDelayedDeliveredBytes != 10 {
		t.Fatalf("wrong wire counters: %+v", stats)
	}
	for i := byte(13); i <= 19; i++ {
		write(server, []byte{i})
	}
	wait("queueing a long-delay datagram", func(s degradedLinkStats) bool { return s.ImpairedInputPackets == 19 })
	link.SetMode(degradedLinkBlackout)
	write(server, []byte{99})
	wait("blackout and pending discard", func(s degradedLinkStats) bool {
		return s.BlackoutDroppedPackets == 1 && s.StaleDroppedPackets != 0
	})
	write(stranger, []byte{50})
	wait("rejecting a non-handshake during recovery", func(s degradedLinkStats) bool { return s.RejectedPeerPackets == 2 })
	write(replacement, challenge)
	if got := read(server); !bytes.Equal(got, challenge) {
		t.Fatalf("replacement challenge did not reach server %v", got)
	}
	write(first, challenge)
	wait("rejecting retired source port", func(s degradedLinkStats) bool { return s.RejectedPeerPackets == 3 })
	link.SetMode(degradedLinkClean)
	write(server, []byte{100})
	if got := read(replacement); !bytes.Equal(got, []byte{100}) {
		t.Fatalf("recovery forwarded stale queued data %v", got)
	}
	if err := link.Close(); err != nil {
		t.Fatal(err)
	}
	stats = link.Stats()
	if stats.PeerChanges != 1 || stats.UplinkPackets != 3 || stats.UplinkBytes != 1025 || stats.QueueHighWater == 0 || stats.QueueOverflowPackets != 0 {
		t.Fatalf("wrong relay lifecycle counters: %+v", stats)
	}
}

func TestDegradedLinkBlackoutDiscardsPendingEvenWhenModeChangedAgain(t *testing.T) {
	link := &degradedLink{}
	state := degradedLinkState{pending: degradedDatagrams{{data: []byte{1}}}, pendingBytes: 1}
	now := time.Now()
	link.SetMode(degradedLinkImpaired)
	link.SetMode(degradedLinkBlackout)
	link.SetMode(degradedLinkClean)
	if current := link.syncMode(&state, now); current != degradedLinkClean || len(state.pending) != 0 ||
		state.pendingBytes != 0 || state.stats.StaleDroppedPackets != 1 || state.stats.StaleDroppedBytes != 1 ||
		!state.rebindUntil.Equal(now.Add(degradedLinkRebindTime)) {
		t.Fatalf("rapid blackout transition left stale data or failed to allow rebinding: mode=%v, state=%+v", current, state)
	}
}
