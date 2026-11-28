package netcode

import "testing"

func TestRoomMembershipRetainsOrderedChangesAndResetsAtGap(t *testing.T) {
	room := &Room{membership: roomMembership{changed: make(chan struct{})}}
	member := RoomSeatMembership{Principal: "one", Actor: 1, State: MemberConnected}
	room.membership.publish([]RoomSeatMembership{member})
	baseline := room.Membership(0)
	if !baseline.Reset || baseline.Revision != 1 || len(baseline.Members) != 1 || baseline.Members[0] != member {
		t.Fatalf("unexpected initial snapshot: %+v", baseline)
	}
	held := member
	held.State = MemberReconnecting
	room.membership.publish([]RoomSeatMembership{held})
	room.membership.publish([]RoomSeatMembership{member})
	room.membership.publish([]RoomSeatMembership{member})
	select {
	case <-baseline.Changed:
	default:
		t.Fatal("a new revision did not wake the watcher")
	}
	updates := room.Membership(baseline.Revision)
	if updates.Reset || updates.Revision != 3 || len(updates.Changes) != 2 ||
		updates.Changes[0].Updates[0] != held || updates.Changes[1].Updates[0] != member {
		t.Fatalf("reconnect transitions were not retained in order: %+v", updates)
	}
	updates.Members[0].Principal = "corruption"
	updates.Changes[0].Updates[0].Principal = "corruption"
	if retry := room.Membership(baseline.Revision); retry.Members[0] != member || retry.Changes[0].Updates[0] != held {
		t.Fatal("reader changed the authoritative snapshots")
	}
	for range roomMembershipRetention {
		room.membership.publish(nil)
		room.membership.publish([]RoomSeatMembership{member})
	}
	if gap := room.Membership(updates.Revision); !gap.Reset || len(gap.Changes) != 0 ||
		len(gap.Members) != 1 || gap.Members[0] != member {
		t.Fatalf("evicted history did not require a full baseline: %+v", gap)
	}
}
