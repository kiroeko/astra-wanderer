package netcode

import (
	"math/bits"
	"slices"
)

const maxEventRecipientIDs = 64

// EventRecipients selects among the room's welcomed seats. Only nil includes
// every eligible seat, and an empty non-nil Only includes none. Except removes
// seats from the result. Both lists contain ActorIDs from this room.
type EventRecipients struct {
	Only   []ActorID
	Except []ActorID `json:",omitempty"`
}

func normalizeEventRecipients(recipients *EventRecipients) (*EventRecipients, bool) {
	if recipients == nil || recipients.Only == nil && len(recipients.Except) == 0 {
		return nil, true
	}
	for _, ids := range [][]ActorID{recipients.Only, recipients.Except} {
		if len(ids) > maxEventRecipientIDs || slices.Contains(ids, 0) {
			return nil, false
		}
	}
	normalized := &EventRecipients{Only: normalizeEventRecipientIDs(recipients.Only)}
	if len(recipients.Except) != 0 {
		normalized.Except = normalizeEventRecipientIDs(recipients.Except)
	}
	return normalized, true
}

func normalizeEventRecipientIDs(ids []ActorID) []ActorID {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (recipients *EventRecipients) includes(id ActorID) bool {
	if recipients.Only != nil {
		if _, included := slices.BinarySearch(recipients.Only, id); !included {
			return false
		}
	}
	_, excluded := slices.BinarySearch(recipients.Except, id)
	return !excluded
}

// A frame has at most 64 events. Preserve original indices when projecting.
func targetedEventMask(events []WorldEvent) uint64 {
	var mask uint64
	for index := range events {
		if events[index].Recipients != nil {
			mask |= uint64(1) << index
		}
	}
	return mask
}

func excludedEventMask(events []WorldEvent, targeted uint64, id ActorID) uint64 {
	var excluded uint64
	for targeted != 0 {
		index := bits.TrailingZeros64(targeted)
		bit := uint64(1) << index
		targeted &^= bit
		if !events[index].Recipients.includes(id) {
			excluded |= bit
		}
	}
	return excluded
}
