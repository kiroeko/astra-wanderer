package backend

// AuthorityEpoch identifies this room's logical authority timeline.
func (m MemberRoom) AuthorityEpoch() uint64 {
	if m.room == nil {
		return 0
	}
	return m.room.Epoch()
}
