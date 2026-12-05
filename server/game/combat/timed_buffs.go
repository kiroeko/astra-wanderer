package combat

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

var ErrBuffActive = &httpapi.HTTPError{Status: http.StatusConflict, Code: "character_buff_active",
	Message: "the target still has a buff that blocks this effect"}

// A full formation, including its buffs, must fit the seat admission budget.
const MaxTimedBuffLayers = 16

type CombatModifiers struct {
	Attack  int32 `json:"attack,omitempty"`
	Defense int32 `json:"defense,omitempty"`
}

type TimedBuffRule struct {
	Key             string `json:"key"`
	DurationSeconds int32  `json:"duration_seconds"`
	MaxStacks       int    `json:"max_stacks,omitempty"`
	ExclusiveGroup  string `json:"exclusive_group,omitempty"`
	Priority        int32  `json:"priority,omitempty"`
	BlockReapply    bool   `json:"block_reapply,omitempty"`
	CombatModifiers
}

func (rule TimedBuffRule) Valid() bool {
	return keys.Valid(rule.Key, 64) && rule.DurationSeconds > 0 && rule.DurationSeconds <= 86400 &&
		rule.MaxStacks >= 0 && rule.MaxStacks <= MaxTimedBuffLayers && (!rule.BlockReapply || rule.MaxStacks <= 1) &&
		(rule.ExclusiveGroup == "" || keys.Valid(rule.ExclusiveGroup, 64)) && rule.Attack >= 0 && rule.Attack <= 1_000_000 &&
		rule.Defense >= 0 && rule.Defense <= 1_000_000
}

type TimedBuff struct {
	Character   string        `json:"character_id"`
	Key         string        `json:"key"`
	ExpiresAt   time.Time     `json:"expires_at"`
	Layer       uint64        `json:"layer"`
	Rule        TimedBuffRule `json:"rule"`
	RemainingMS int64         `json:"remaining_ms,omitempty"`
}

// ApplyTimedBuffTx replaces the oldest layer at the configured stack cap.
// A reapplication lock rejects instead, preserving its original expiry.
func ApplyTimedBuffTx(ctx context.Context, tx *sql.Tx, character string, rule TimedBuffRule) (TimedBuff, error) {
	if !rule.Valid() {
		return TimedBuff{}, postgres.ErrInvalid
	}
	var locked string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM characters WHERE id=$1 FOR NO KEY UPDATE`, character).Scan(&locked); err != nil {
		return TimedBuff{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_character_buffs WHERE character_id=$1 AND expires_at<=clock_timestamp()`, character); err != nil {
		return TimedBuff{}, err
	}
	var layers int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM player_character_buffs WHERE character_id=$1 AND buff_key=$2`, character, rule.Key).Scan(&layers); err != nil {
		return TimedBuff{}, err
	}
	if rule.BlockReapply && layers != 0 {
		return TimedBuff{}, ErrBuffActive
	}
	limit := max(1, rule.MaxStacks)
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_character_buffs WHERE layer IN (
		SELECT layer FROM player_character_buffs WHERE character_id=$1 AND buff_key=$2 ORDER BY layer DESC OFFSET $3)`,
		character, rule.Key, limit); err != nil {
		return TimedBuff{}, err
	}
	buff := TimedBuff{Character: character, Key: rule.Key, Rule: rule}
	raw, _ := json.Marshal(rule)
	if layers >= limit {
		err := tx.QueryRowContext(ctx, `UPDATE player_character_buffs SET expires_at=clock_timestamp()+$3::integer*INTERVAL '1 second',rule=$4::jsonb
			WHERE layer=(SELECT min(layer) FROM player_character_buffs WHERE character_id=$1 AND buff_key=$2)
			RETURNING layer,expires_at`, character, rule.Key, rule.DurationSeconds, raw).Scan(&buff.Layer, &buff.ExpiresAt)
		return buff, err
	}
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM player_character_buffs WHERE character_id=$1`, character).Scan(&total); err != nil {
		return TimedBuff{}, err
	}
	if total >= MaxTimedBuffLayers {
		return TimedBuff{}, ErrBuffActive
	}
	err := tx.QueryRowContext(ctx, `INSERT INTO player_character_buffs(character_id,buff_key,expires_at,rule)
		VALUES($1,$2,clock_timestamp()+$3::integer*INTERVAL '1 second',$4::jsonb) RETURNING layer,expires_at`,
		character, rule.Key, rule.DurationSeconds, raw).Scan(&buff.Layer, &buff.ExpiresAt)
	return buff, err
}

func ReadTimedBuffs(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, account string) ([]TimedBuff, error) {
	rows, err := db.QueryContext(ctx, `SELECT b.character_id,b.buff_key,b.expires_at,b.layer,b.rule FROM player_character_buffs b
		JOIN characters c ON c.id=b.character_id WHERE c.account_id=$1 AND b.expires_at>statement_timestamp()
		ORDER BY b.character_id,b.layer`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	buffs := []TimedBuff{}
	for rows.Next() {
		var buff TimedBuff
		var raw []byte
		if err := rows.Scan(&buff.Character, &buff.Key, &buff.ExpiresAt, &buff.Layer, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &buff.Rule); err != nil {
			return nil, err
		}
		buffs = append(buffs, buff)
	}
	return buffs, rows.Err()
}

func ReadCharacterBuffs(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, character string) ([]TimedBuff, error) {
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_object('character_id',character_id,
		'key',buff_key,'expires_at',expires_at,'layer',layer,'rule',rule) ORDER BY layer),'[]')
		FROM player_character_buffs WHERE character_id=$1 AND expires_at>clock_timestamp()`, character).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var buffs []TimedBuff
	err = json.Unmarshal(raw, &buffs)
	return buffs, err
}

func BuffTimeRemaining(buffs []TimedBuff, now time.Time) []TimedBuff {
	buffs = slices.Clone(buffs)
	for i := range buffs {
		buffs[i].RemainingMS = max(0, buffs[i].ExpiresAt.Sub(now).Milliseconds())
	}
	return slices.DeleteFunc(buffs, func(buff TimedBuff) bool { return buff.RemainingMS == 0 })
}

func ValidTimedBuffs(buffs []TimedBuff) bool {
	if len(buffs) > MaxTimedBuffLayers {
		return false
	}
	var last uint64
	for _, buff := range buffs {
		if buff.Layer <= last || buff.Key != buff.Rule.Key || !buff.Rule.Valid() || buff.ExpiresAt.IsZero() ||
			buff.RemainingMS < 0 || buff.RemainingMS > int64(buff.Rule.DurationSeconds)*1000+1000 {
			return false
		}
		last = buff.Layer
	}
	return true
}

type LiveBuff struct {
	Rule   TimedBuffRule
	Layer  uint64
	Until  netcode.Tick
	Stored bool
}

func StartLiveBuffs(buffs []TimedBuff, at netcode.Tick, hz uint32) []LiveBuff {
	live := make([]LiveBuff, 0, len(buffs))
	for _, buff := range buffs {
		if buff.RemainingMS > 0 {
			live = append(live, LiveBuff{Rule: buff.Rule, Layer: buff.Layer, Until: at + netcode.Tick((buff.RemainingMS*int64(hz)+999)/1000), Stored: true})
		}
	}
	return live
}

func ReplaceStoredBuffs(current []LiveBuff, stored []TimedBuff, tick netcode.Tick, hz uint32) []LiveBuff {
	current = slices.DeleteFunc(current, func(buff LiveBuff) bool { return buff.Stored || buff.Until <= tick })
	return append(current, StartLiveBuffs(stored, tick, hz)...)
}

func ApplySkillBuff(current []LiveBuff, rule TimedBuffRule, tick netcode.Tick, hz uint32) []LiveBuff {
	if rule.Key == "" {
		return current
	}
	current = slices.DeleteFunc(current, func(buff LiveBuff) bool { return buff.Until <= tick })
	var count int
	var sequence uint64 = 1 << 63
	oldest := -1
	for i, buff := range current {
		sequence = max(sequence, buff.Layer)
		if !buff.Stored && buff.Rule.Key == rule.Key {
			count++
			if oldest == -1 || buff.Layer < current[oldest].Layer {
				oldest = i
			}
		}
	}
	if count != 0 && rule.BlockReapply {
		return current
	}
	if count >= max(1, rule.MaxStacks) {
		current[oldest].Until = tick + netcode.Tick(rule.DurationSeconds)*netcode.Tick(hz)
		current[oldest].Rule = rule
		return current
	}
	if len(current) >= MaxTimedBuffLayers*2 {
		return current
	}
	return append(current, LiveBuff{Rule: rule, Layer: sequence + 1, Until: tick + netcode.Tick(rule.DurationSeconds)*netcode.Tick(hz)})
}

// EffectiveModifiers selects one live layer per exclusive group, then sums
// the modifiers of the winners and the ungrouped layers.
func EffectiveModifiers(buffs []LiveBuff, tick netcode.Tick) CombatModifiers {
	var result CombatModifiers
	for i, buff := range buffs {
		if buff.Until <= tick {
			continue
		}
		if group := buff.Rule.ExclusiveGroup; group != "" && slices.ContainsFunc(buffs, func(other LiveBuff) bool {
			return other.Until > tick && other.Rule.ExclusiveGroup == group && (other.Rule.Priority > buff.Rule.Priority ||
				other.Rule.Priority == buff.Rule.Priority && other.Layer < buffs[i].Layer)
		}) {
			continue
		}
		result.Attack = min(1_000_000, result.Attack+buff.Rule.Attack)
		result.Defense = min(1_000_000, result.Defense+buff.Rule.Defense)
	}
	return result
}
