package game

import (
	"context"
	"database/sql"
	"log/slog"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func LoadExpeditionRoomStart(ctx context.Context, tx *sql.Tx, world string, layout *exploration.Layout,
	rate uint32, persistRefreshes bool) ([]byte, error) {
	rank := exploration.WorldRank{Revision: 1, Level: 1}
	if layout.UsesWorldRank() {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(s.world_level_revision,1),COALESCE(s.world_level,1)
			FROM world_states w LEFT JOIN player_saves s ON s.account_id=w.owner_id WHERE w.id=$1`, world).
			Scan(&rank.Revision, &rank.Level); err != nil {
			return nil, err
		}
	}
	var cooldowns []exploration.GuardCooldown
	if persistRefreshes {
		var err error
		cooldowns, err = exploration.LoadGuardCooldowns(ctx, tx, world, layout, rate)
		if err != nil {
			return nil, err
		}
	}
	if layout.HasGuardActivations() {
		activated, err := exploration.LoadGuardActivationsTx(ctx, tx, world, layout)
		if err != nil {
			return nil, err
		}
		cooldowns = append(cooldowns, activated...)
	}
	return exploration.EncodeRoomStart(rank, cooldowns), nil
}

func (s *Service) rankedPersonalRoom(room directory.RoomView) bool {
	layout := s.layouts[room.Mode]
	return room.Personal && room.WorldID != "" && layout != nil && layout.UsesWorldRank()
}

// publishWorldCombatRank runs after a successful progression commit. A
// temporarily unavailable host catches up through the local projection loop.
func (s *Service) publishWorldCombatRank(ctx context.Context, owner string) {
	if s.OwnedPersonalRooms == nil || s.SignalRoom == nil {
		return
	}
	work, finish := context.WithTimeout(ctx, 750*time.Millisecond)
	defer finish()
	rooms, err := s.OwnedPersonalRooms(work, owner)
	if err != nil || !slices.ContainsFunc(rooms, s.rankedPersonalRoom) {
		return
	}
	var rank exploration.WorldRank
	if err := s.Store.DB().QueryRowContext(work, `SELECT world_level_revision,world_level FROM player_saves WHERE account_id=$1`, owner).
		Scan(&rank.Revision, &rank.Level); err != nil {
		return
	}
	payload := rank.Encode()
	for _, room := range rooms {
		if s.rankedPersonalRoom(room) {
			_, _ = s.SignalRoom(work, room.ID, exploration.WorldRankSignal, payload)
		}
	}
}

// RunWorldCombatProjection repairs missed pushes with a batched read of the
// owners of the maps on this host. It never reads the database on a room tick.
func (s *Service) RunWorldCombatProjection(ctx context.Context, localRooms func() []directory.RoomView, logger *slog.Logger) {
	applied := make(map[string]uint64)
	activations := make(map[string]map[uint32]bool)
	bossRespawns := make(map[exploration.ReadyBossRespawn]bool)
	jobs.Periodic(ctx, time.Second, 750*time.Millisecond, nil, func(work context.Context) {
		var rooms []directory.RoomView
		var owners []string
		local := localRooms()
		for _, room := range local {
			if s.rankedPersonalRoom(room) {
				rooms = append(rooms, room)
				owners = append(owners, room.Owner)
			}
		}
		slices.Sort(owners)
		ranks, err := s.worldCombatRanks(work, slices.Compact(owners))
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("World combat rank projection delayed", "error", err)
			}
			return
		}
		retained := make(map[string]uint64, len(rooms))
		for _, room := range rooms {
			last := applied[room.ID]
			if rank := ranks[room.Owner]; rank.Revision > last {
				if _, err := s.SignalRoom(work, room.ID, exploration.WorldRankSignal, rank.Encode()); err == nil {
					last = rank.Revision
				}
			}
			retained[room.ID] = last
		}
		applied = retained
		activations = s.projectGuardActivations(work, local, activations, logger)
		bossRespawns = s.projectBossRespawns(work, local, bossRespawns, logger)
	})
}

func (s *Service) worldCombatRanks(ctx context.Context, owners []string) (map[string]exploration.WorldRank, error) {
	if len(owners) == 0 {
		return nil, nil
	}
	rows, err := s.Store.DB().QueryContext(ctx, `SELECT account_id, world_level_revision, world_level FROM player_saves WHERE account_id=ANY($1::varchar[])`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ranks := make(map[string]exploration.WorldRank, len(owners))
	for rows.Next() {
		var owner string
		var rank exploration.WorldRank
		if err := rows.Scan(&owner, &rank.Revision, &rank.Level); err != nil {
			return nil, err
		}
		ranks[owner] = rank
	}
	return ranks, rows.Err()
}
