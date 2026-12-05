package exploration

import (
	"context"
	"database/sql"
	"encoding/binary"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const BossRespawnSignal = "exploration.boss-respawn"

type BossRespawnMount struct{ Room, World, Map string }

type ReadyBossRespawn struct {
	Room, DefeatRoom string
	Guard            uint32
	Defeat           netcode.Tick
}

func (ready ReadyBossRespawn) Payload() []byte {
	defeat := ready.Defeat
	if ready.Room != ready.DefeatRoom {
		// A freshly mounted map has no local defeat tick for this wait.
		defeat = 0
	}
	return binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint32(nil, ready.Guard), uint64(defeat))
}

func (m Layout) DecodeBossRespawn(payload []byte) (uint32, netcode.Tick, bool) {
	if len(payload) != 12 {
		return 0, 0, false
	}
	guard := binary.LittleEndian.Uint32(payload)
	return guard, netcode.Tick(binary.LittleEndian.Uint64(payload[4:])), guard <= uint32(m.DungeonGuardCount()) && m.IsBossSpawn(guard)
}

// ReadyBossRespawns reads at most one wave per configured boss and mount.
// The release survives pruning its reward station and replacing its room.
func ReadyBossRespawns(ctx context.Context, db *sql.DB, mounts []BossRespawnMount) ([]ReadyBossRespawn, error) {
	if len(mounts) == 0 {
		return nil, nil
	}
	rooms, worlds, maps := make([]string, 0, len(mounts)), make([]string, 0, len(mounts)), make([]string, 0, len(mounts))
	for _, mount := range mounts {
		rooms, worlds, maps = append(rooms, mount.Room), append(worlds, mount.World), append(maps, mount.Map)
	}
	rows, err := db.QueryContext(ctx, `SELECT m.room_id,r.boss_ordinal,r.boss_defeat_room,r.boss_defeat_tick
		FROM unnest($1::varchar[],$2::varchar[],$3::varchar[]) AS m(room_id,world_id,map_key)
		JOIN exploration_guard_refreshes r ON r.world_id=m.world_id AND r.map_key=m.map_key
		WHERE r.boss_ordinal IS NOT NULL AND r.ready_at<=statement_timestamp() ORDER BY m.room_id,r.boss_ordinal`, rooms, worlds, maps)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ready []ReadyBossRespawn
	for rows.Next() {
		var boss ReadyBossRespawn
		if err := rows.Scan(&boss.Room, &boss.Guard, &boss.DefeatRoom, &boss.Defeat); err != nil {
			return nil, err
		}
		ready = append(ready, boss)
	}
	return ready, rows.Err()
}
