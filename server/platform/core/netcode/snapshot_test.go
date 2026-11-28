package netcode

import (
	"bytes"
	"math"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func snapshotOfSize(t *testing.T, size int) *wire.Snapshot {
	t.Helper()
	actor := &wire.Actor{Id: 1, Data: make([]byte, size)}
	snapshot := &wire.Snapshot{Epoch: math.MaxUint64, Tick: math.MaxUint64, Actors: []*wire.Actor{actor},
		LastMoveSequence: 17, LastInputSequence: 5}
	packet := &wire.Packet{Body: &wire.Packet_Snapshot{Snapshot: snapshot}}
	for range 100 {
		if proto.Size(packet) == size {
			return snapshot
		}
		actor.Data = actor.Data[:len(actor.Data)-1]
	}
	t.Fatalf("could not construct exactly %d snapshot bytes", size)
	return nil
}

func joinSnapshotParts(t *testing.T, parts [][]byte) []byte {
	t.Helper()
	if len(parts) < 2 || len(parts) > 5 {
		t.Fatalf("invalid snapshot part count %d", len(parts))
	}
	var epoch, tick uint64
	var total int
	var joined []byte
	for i, data := range parts {
		if len(data) > maxSnapshotDatagramBytes {
			t.Fatalf("snapshot part %d goes past the unreliable datagram budget: %d", i, len(data))
		}
		var packet wire.Packet
		if err := proto.Unmarshal(data, &packet); err != nil {
			t.Fatal(err)
		}
		part := packet.GetSnapshotPart()
		if part == nil {
			t.Fatalf("packet %d is not a snapshot part", i)
		}
		if i == 0 {
			epoch, tick, total = part.Epoch, part.Tick, int(part.TotalBytes)
			if total <= maxSnapshotDatagramBytes || total > MaxPacketBytes ||
				len(parts) != (total+snapshotPartBytes-1)/snapshotPartBytes {
				t.Fatalf("incorrect total bytes %d for %d parts", total, len(parts))
			}
		}
		if part.Epoch != epoch || part.Tick != tick || part.Index != uint32(i) || int(part.TotalBytes) != total ||
			len(part.Data) != min(snapshotPartBytes, total-i*snapshotPartBytes) {
			t.Fatalf("incorrect snapshot part %d header or data size", i)
		}
		joined = append(joined, part.Data...)
	}
	if len(joined) != total {
		t.Fatalf("joined snapshot size %d, want %d", len(joined), total)
	}
	return joined
}

func TestSnapshotDatagramBudgetAndWireRoundTrip(t *testing.T) {
	for _, size := range []int{maxSnapshotDatagramBytes, maxSnapshotDatagramBytes + 1, MaxPacketBytes} {
		snapshot := snapshotOfSize(t, size)
		want := packetBytes(&wire.Packet{Body: &wire.Packet_Snapshot{Snapshot: snapshot}})
		batch := encodeSnapshotBatch(snapshot)
		if size == maxSnapshotDatagramBytes {
			if !bytes.Equal(batch.data, want) || len(batch.parts) != 0 {
				t.Fatal("a snapshot at the datagram budget should use one direct packet")
			}
			continue
		}
		if len(batch.data) != 0 || !bytes.Equal(joinSnapshotParts(t, batch.parts), want) {
			t.Fatalf("fragmentation did not preserve the %d-byte encoded snapshot", size)
		}
	}
}

func TestFragmentedSnapshotFlushReplacesWholeBatchAndStopsOnRefusal(t *testing.T) {
	p := newPeer(1, 32)
	first := snapshotOfSize(t, MaxPacketBytes)
	second := snapshotOfSize(t, MaxPacketBytes)
	first.Tick--
	p.snapshot.Store(encodeSnapshotBatch(first))
	latest := encodeSnapshotBatch(second)
	p.snapshot.Store(latest)
	p.reliable <- []byte("result")
	p.pong.Store(&datagram{data: []byte("pong")})
	p.pages <- []byte("records")
	p.unreliableEvents.Store(&datagram{data: []byte("effects")})
	p.recordProjection.Store(&datagram{data: []byte("projection")})
	transport := &eventSendTransport{congested: string(latest.parts[1])}
	server := &Server{transport: transport}
	if !server.flush(p) || p.snapshot.Load() != nil || p.staged != nil || p.stagedPage != nil {
		t.Fatal("refused snapshot part changed the connection or left work to retry")
	}
	want := []eventSendAttempt{
		{"result", Reliable}, {"pong", Unreliable}, {"records", Reliable},
		{string(latest.parts[0]), Unreliable}, {string(latest.parts[1]), Unreliable},
		{"effects", Unreliable}, {"projection", Unreliable},
	}
	if !slices.Equal(transport.attempts, want) {
		t.Fatal("send order did not protect reliable work or stop at the first refused part")
	}
	transport.attempts = nil
	p.reliable <- []byte("next-result")
	if !server.flush(p) || !slices.Equal(transport.attempts, []eventSendAttempt{{"next-result", Reliable}}) {
		t.Fatal("fragment siblings were retried or delayed the next receipt")
	}
}

func TestFragmentedSnapshotYieldsToRefusedControlButStillTriesAfterPage(t *testing.T) {
	p := newPeer(1, 32)
	batch := encodeSnapshotBatch(snapshotOfSize(t, maxSnapshotDatagramBytes+1))
	p.reliable <- []byte("welcome")
	p.snapshot.Store(batch)
	transport := &eventSendTransport{congested: "welcome"}
	server := &Server{transport: transport}
	if !server.flush(p) || !slices.Equal(transport.attempts, []eventSendAttempt{{"welcome", Reliable}}) || p.snapshot.Load() != nil {
		t.Fatal("fragmented snapshot was attempted before the first reliable control was sent")
	}

	transport.attempts = nil
	transport.congested = "records"
	p.pages <- []byte("records")
	p.snapshot.Store(batch)
	if !server.flush(p) || !slices.Equal(transport.attempts, []eventSendAttempt{
		{"welcome", Reliable}, {"records", Reliable}, {string(batch.parts[0]), Unreliable}, {string(batch.parts[1]), Unreliable},
	}) || p.stagedPage == nil {
		t.Fatal("a refused record page did not get its opportunity before the smaller snapshot parts")
	}

	transport.attempts = nil
	transport.congested = "result"
	p.reliable <- []byte("result")
	p.snapshot.Store(batch)
	if !server.flush(p) || !slices.Equal(transport.attempts, []eventSendAttempt{{"result", Reliable}, {"records", Reliable}}) ||
		p.snapshot.Load() != nil || p.staged == nil || p.stagedPage != nil {
		t.Fatal("large optional work competed with a refused receipt after joining")
	}
}
