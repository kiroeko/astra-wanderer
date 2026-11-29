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

// Keep the mask comparable so observers with identical exclusions can reuse
// a projection. Bits refer to original frame indices in every event lane.
type eventIndexMask [(MaxRoomEventsPerTick + 63) / 64]uint64

func (mask *eventIndexMask) contains(index int) bool {
	return mask[index/64]&(uint64(1)<<(index%64)) != 0
}

func targetedEventMask(events []WorldEvent) eventIndexMask {
	var mask eventIndexMask
	for index := range events {
		if events[index].Recipients != nil {
			mask[index/64] |= uint64(1) << (index % 64)
		}
	}
	return mask
}

func excludedEventMask(events []WorldEvent, targeted *eventIndexMask, id ActorID) eventIndexMask {
	var excluded eventIndexMask
	for word, set := range targeted[:(len(events)+63)/64] {
		for set != 0 {
			bit := bits.TrailingZeros64(set)
			set &= set - 1
			if !events[word*64+bit].Recipients.includes(id) {
				excluded[word] |= uint64(1) << bit
			}
		}
	}
	return excluded
}
