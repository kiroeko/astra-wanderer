package combat

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

var ErrBuffActive = &httpapi.HTTPError{Status: http.StatusConflict, Code: "character_buff_active",
	Message: "the target still has a buff that blocks this effect"}

// TimedBuffRule defines a non-stacking character effect that expires in real time.
type TimedBuffRule struct {
	Key             string `json:"key"`
	DurationSeconds int32  `json:"duration_seconds"`
}

func (rule TimedBuffRule) Valid() bool {
	return keys.Valid(rule.Key, 64) && rule.DurationSeconds > 0
}

type TimedBuff struct {
	Character string    `json:"character_id"`
	Key       string    `json:"key"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ApplyTimedBuffTx starts a fresh duration from the database clock. A current
// restriction stays in place even when the character leaves the simulation.
func ApplyTimedBuffTx(ctx context.Context, tx *sql.Tx, character string, rule TimedBuffRule) (TimedBuff, error) {
	if !rule.Valid() {
		return TimedBuff{}, postgres.ErrInvalid
	}
	buff := TimedBuff{Character: character, Key: rule.Key}
	err := tx.QueryRowContext(ctx, `INSERT INTO player_character_buffs (character_id,buff_key,expires_at)
		VALUES ($1,$2,clock_timestamp()+$3::integer*INTERVAL '1 second')
		ON CONFLICT (character_id,buff_key) DO UPDATE SET expires_at=EXCLUDED.expires_at
		WHERE player_character_buffs.expires_at<=clock_timestamp() RETURNING expires_at`, character, rule.Key, rule.DurationSeconds).
		Scan(&buff.ExpiresAt)
	if postgres.IsMissing(err) {
		return TimedBuff{}, ErrBuffActive
	}
	return buff, err
}

func ReadTimedBuffs(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, account string) ([]TimedBuff, error) {
	rows, err := db.QueryContext(ctx, `SELECT b.character_id,b.buff_key,b.expires_at FROM player_character_buffs b
		JOIN characters c ON c.id=b.character_id WHERE c.account_id=$1 AND b.expires_at>statement_timestamp()
		ORDER BY b.character_id,b.buff_key`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	buffs := []TimedBuff{}
	for rows.Next() {
		var buff TimedBuff
		if err := rows.Scan(&buff.Character, &buff.Key, &buff.ExpiresAt); err != nil {
			return nil, err
		}
		buffs = append(buffs, buff)
	}
	return buffs, rows.Err()
}
