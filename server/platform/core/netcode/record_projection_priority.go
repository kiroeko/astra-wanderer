package netcode

import "slices"

// RecordProjectionPriority applies to the discardable copy of an established
// field. Its reliable lifetime, visibility and baseline are scheduled independently.
type RecordProjectionPriority int

const (
	RecordProjectionLow    RecordProjectionPriority = -1
	RecordProjectionNormal RecordProjectionPriority = 0
	RecordProjectionHigh   RecordProjectionPriority = 1
)

const (
	// A quarter of the payload is reserved for a rotation across all anchors.
	// A valid individual scalar fits even when every ranked candidate is high.
	fairProjectionBytes = maxRecordProjectionBytes / 4
	fairProjectionItems = maxRecordProjectionItems / 4
	fairProjectionScan  = maxProjectionScan / 2
	rankProjectionScan  = maxProjectionScan - fairProjectionScan
)

type projectionCandidate struct {
	record     RoomRecord
	anchorTick uint64
	priority   RecordProjectionPriority
}

type projectionWindow struct{ start, cursor regionRecordKey }

func (r *Room) buildPrioritizedRecordProjection(s *seat, frame Frame, start, rankStart regionRecordKey) (
	*datagram, regionRecordKey, regionRecordKey,
) {
	anchors := s.projectionAnchors
	if len(anchors) == 0 {
		return nil, regionRecordKey{}, regionRecordKey{}
	}
	observer, found := findControlledActor(frame.Actors, s.id)
	if !found {
		return nil, start, rankStart
	}
	index, _ := slices.BinarySearchFunc(anchors, start, compareProjectionAnchor)
	index %= len(anchors)
	fairStart := index
	fairScanned := 0
	projection := newRecordProjectionPacket(r.epoch, r.tick)
	for range min(len(anchors), fairProjectionScan) {
		anchor := anchors[index]
		if record, visible := r.projectedRecord(anchor, observer, frame.Records); visible &&
			!projection.add(record, anchor.anchorTick, fairProjectionBytes) {
			break // A visible key that did not fit stays at the front of the fair rotation.
		}
		fairScanned++
		index = (index + 1) % len(anchors)
		if len(projection.message.Items) == fairProjectionItems {
			break
		}
	}
	fairCursor := anchors[index].key

	index, _ = slices.BinarySearchFunc(anchors, rankStart, compareProjectionAnchor)
	index %= len(anchors)
	rankFirst := index
	var storage [rankProjectionScan]projectionCandidate
	candidates := storage[:0]
	for range min(len(anchors), rankProjectionScan) {
		anchor := anchors[index]
		inFairWindow := (index-fairStart+len(anchors))%len(anchors) < fairScanned
		if !inFairWindow {
			if record, visible := r.projectedRecord(anchor, observer, frame.Records); visible {
				priority := max(RecordProjectionLow, min(RecordProjectionHigh, r.projectionPriority(observer, record)))
				candidates = append(candidates, projectionCandidate{record, anchor.anchorTick, priority})
			}
		}
		index = (index + 1) % len(anchors)
	}
	// Advance by at most a window. When the full index was inspected, move the
	// front anyway so equal-priority candidates do not start at the same key.
	rankCursor := anchors[(rankFirst+min(rankProjectionScan, len(anchors)-1))%len(anchors)].key
	for priority := RecordProjectionHigh; priority >= RecordProjectionLow; priority-- {
		for _, candidate := range candidates {
			if candidate.priority != priority {
				continue
			}
			if len(projection.message.Items) == maxRecordProjectionItems {
				return projection.datagram(), fairCursor, rankCursor
			}
			projection.add(candidate.record, candidate.anchorTick, maxRecordProjectionBytes)
		}
	}
	return projection.datagram(), fairCursor, rankCursor
}
