package backend

import (
	"context"
	"log/slog"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/presence"
)

// RunRoomFriendPresence publishes only connected seats for games that opted
// into the live-seat friend policy. Each host publishes its own observations.
func (a *API) RunRoomFriendPresence(ctx context.Context) {
	if !a.friends.RequireLiveSeat || a.rooms.network == nil {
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
