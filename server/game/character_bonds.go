package game

import (
	"context"
	"database/sql"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const microsPerSecond = int64(time.Second / time.Microsecond)

// The seat checkpoint is already fenced by the room authority. A sample is
// cumulative for one admission, whose identity survives reconnect and recovery.
func saveCharacterBonds(ctx context.Context, tx *sql.Tx, account, room string, seat netcode.ActorID, control *combat.FormationControl) error {
	if control == nil {
		return nil
	}
	if seat == 0 || !keys.Valid(room, 64) || control.Rate < 1 || control.Rate > 240 || control.Since == 0 || control.Since > math.MaxInt64 {
		return postgres.ErrInvalid
	}
	for _, character := range slices.Sorted(maps.Keys(control.Ticks)) {
		ticks := control.Ticks[character]
		if !keys.Valid(character, 64) || ticks == 0 || ticks > uint64(math.MaxInt64/microsPerSecond) {
			return postgres.ErrInvalid
		}
		micros := int64(ticks) * microsPerSecond / int64(control.Rate)
		_, err := tx.ExecContext(ctx, `INSERT INTO player_character_bonds AS bond
			(character_id,control_micros,room_id,seat_actor,control_start,sample_micros)
			SELECT id,$6,$3,$4,$5,$6 FROM characters WHERE account_id=$1 AND id=$2
			ON CONFLICT (character_id) DO UPDATE SET
			control_micros=bond.control_micros+EXCLUDED.sample_micros-CASE
				WHEN (bond.room_id,bond.seat_actor,bond.control_start)=(EXCLUDED.room_id,EXCLUDED.seat_actor,EXCLUDED.control_start)
				THEN bond.sample_micros ELSE 0 END,
			room_id=EXCLUDED.room_id,seat_actor=EXCLUDED.seat_actor,control_start=EXCLUDED.control_start,sample_micros=EXCLUDED.sample_micros
			WHERE (bond.room_id,bond.seat_actor,bond.control_start) IS DISTINCT FROM (EXCLUDED.room_id,EXCLUDED.seat_actor,EXCLUDED.control_start)
			OR bond.sample_micros < EXCLUDED.sample_micros`, account, character, room, seat, int64(control.Since), micros)
		if err != nil {
			return err
		}
	}
	return nil
}
