package netcode

import "github.com/kiroeko/astra-wanderer/server/platform/core/wire"

const (
	// GNS promotes unreliable messages above 16,500 bytes to reliable.
	maxSnapshotDatagramBytes = 16 << 10
	snapshotPartBytes        = maxSnapshotDatagramBytes - 64 // Maximum data, reserving room for both protobuf envelopes.
)

// Each publication replaces the entire pending batch, including all parts.
type snapshotBatch struct {
	data  []byte
	parts [][]byte
}

func (s *snapshotBatch) fragmentBytes() int {
	var total int
	for _, part := range s.parts {
		total += len(part)
	}
	return total
}

func encodeSnapshotBatch(snapshot *wire.Snapshot) *snapshotBatch {
	data := packetBytes(&wire.Packet{Body: &wire.Packet_Snapshot{Snapshot: snapshot}})
	if len(data) <= maxSnapshotDatagramBytes {
		return &snapshotBatch{data: data}
	}
	parts := make([][]byte, 0, (len(data)+snapshotPartBytes-1)/snapshotPartBytes)
	for offset := 0; offset < len(data); offset += snapshotPartBytes {
		parts = append(parts, packetBytes(&wire.Packet{Body: &wire.Packet_SnapshotPart{SnapshotPart: &wire.SnapshotPart{
			Epoch: snapshot.Epoch, Tick: snapshot.Tick, TotalBytes: uint32(len(data)), Index: uint32(len(parts)),
			Data: data[offset:min(offset+snapshotPartBytes, len(data))],
		}}}))
	}
	return &snapshotBatch{parts: parts}
}
