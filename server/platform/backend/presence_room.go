package backend

import (
	"context"
	"log/slog"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/presence"
)

// RunRoomFriendPresence publishes connected seats for friend lists and visits.
// Each host publishes its own observations.
func (a *API) RunRoomFriendPresence(ctx context.Context) {
	if a.rooms.network == nil || !a.friends.RequireLiveSeat && !a.rooms.watchesVisitorOwnerPresence() {
		return
	}
	job := maintenanceJob{failure: "Room friend presence delayed", run: a.rooms.refreshFriendPresence, level: slog.LevelWarn}
	job.serve(ctx, a.logger)
}

func (r *Rooms) refreshFriendPresence(ctx context.Context) error {
	if !r.LeaseActive() {
		return nil
	}
	placements := r.placementSnapshot()
	rooms := make(map[*netcode.Room]bool)
	for _, placed := range placements {
		rooms[placed.room] = true
	}
	sessions := make(map[string]bool)
	for room := range rooms {
		if room == nil || room.Closed() {
			continue
		}
		for _, member := range room.Members() {
			placed := placements[member.Principal]
			if member.State == netcode.MemberConnected && placed.room == room && placed.access.Session != "" {
				sessions[placed.access.Session] = true
			}
		}
	}
	return presence.RenewLiveSeats(ctx, r.store.db, slices.Sorted(maps.Keys(sessions)))
}
