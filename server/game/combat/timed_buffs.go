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
	Character string        `json:"character_id"`
	Key       string        `json:"key"`
	ExpiresAt time.Time     `json:"expires_at"`
	Layer     uint64        `json:"layer"`
	Rule      TimedBuffRule `json:"rule"`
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

// StoredBuffLayers brings the runtime fields to the room. It omits fields the
// owner and the persistence rule already supply, such as duration and stack cap.
func StoredBuffLayers(buffs []TimedBuff) []LiveBuff {
	if len(buffs) == 0 {
		return nil
	}
	layers := make([]LiveBuff, 0, len(buffs))
	for _, buff := range buffs {
		layer := buff.Rule.liveLayer(buff.Layer)
		layer.Key = ""
		layer.ExpiresAtMS = buff.ExpiresAt.UnixMilli()
		layers = append(layers, layer)
	}
	return layers
}

func validStoredBuffLayers(buffs []LiveBuff) bool {
	if len(buffs) > MaxTimedBuffLayers {
		return false
	}
	var last uint64
	for _, buff := range buffs {
		if buff.Key != "" || buff.ExclusiveGroup != "" && !keys.Valid(buff.ExclusiveGroup, 64) ||
			buff.Attack < 0 || buff.Attack > 1_000_000 || buff.Defense < 0 || buff.Defense > 1_000_000 ||
			buff.Layer <= last || buff.ExpiresAtMS <= 0 || buff.UntilTick != 0 {
			return false
		}
		last = buff.Layer
	}
	return true
}

type LiveBuff struct {
	Key            string       `json:"key,omitempty"`
	Layer          uint64       `json:"layer"`
	ExpiresAtMS    int64        `json:"expires_at_ms,omitempty"`
	UntilTick      netcode.Tick `json:"until_tick,omitempty"`
	ExclusiveGroup string       `json:"group,omitempty"`
	Priority       int32        `json:"priority,omitempty"`
	CombatModifiers
}

func (rule TimedBuffRule) liveLayer(id uint64) LiveBuff {
	return LiveBuff{Key: rule.Key, Layer: id, ExclusiveGroup: rule.ExclusiveGroup, Priority: rule.Priority, CombatModifiers: rule.CombatModifiers}
}

func (buff LiveBuff) expired(tick netcode.Tick, wallTimeMS int64) bool {
	if buff.ExpiresAtMS != 0 {
		return wallTimeMS >= buff.ExpiresAtMS
	}
	return tick >= buff.UntilTick
}

func ReplaceStoredBuffs(current, stored []LiveBuff, tick netcode.Tick) []LiveBuff {
	current = slices.DeleteFunc(current, func(buff LiveBuff) bool { return buff.ExpiresAtMS != 0 || buff.UntilTick <= tick })
	return append(current, stored...)
}

func ApplySkillBuff(current []LiveBuff, rule TimedBuffRule, tick netcode.Tick, wallTimeMS int64, hz uint32) []LiveBuff {
	if rule.Key == "" {
		return current
	}
	current = slices.DeleteFunc(current, func(buff LiveBuff) bool { return buff.expired(tick, wallTimeMS) })
	var count int
	var sequence uint64 = 1 << 63
	oldest := -1
	for i, buff := range current {
		sequence = max(sequence, buff.Layer)
		if buff.ExpiresAtMS == 0 && buff.Key == rule.Key {
			count++
			if oldest == -1 || buff.Layer < current[oldest].Layer {
				oldest = i
			}
		}
	}
	if count != 0 && rule.BlockReapply {
		return current
	}
	until := tick + netcode.Tick(rule.DurationSeconds)*netcode.Tick(hz)
	if count >= max(1, rule.MaxStacks) {
		layer := rule.liveLayer(current[oldest].Layer)
		layer.UntilTick = until
		current[oldest] = layer
		return current
	}
	if len(current) >= MaxTimedBuffLayers*2 {
		return current
	}
	layer := rule.liveLayer(sequence + 1)
	layer.UntilTick = until
	return append(current, layer)
}

// EffectiveModifiers selects one live layer per exclusive group, then sums
// the modifiers of the winners and the ungrouped layers.
func EffectiveModifiers(buffs []LiveBuff, tick netcode.Tick, wallTimeMS int64) CombatModifiers {
	var result CombatModifiers
	for _, buff := range buffs {
		if buff.expired(tick, wallTimeMS) {
			continue
		}
		if group := buff.ExclusiveGroup; group != "" && slices.ContainsFunc(buffs, func(other LiveBuff) bool {
			return !other.expired(tick, wallTimeMS) && other.ExclusiveGroup == group && (other.Priority > buff.Priority ||
				other.Priority == buff.Priority && other.Layer < buff.Layer)
		}) {
			continue
		}
		result.Attack = min(1_000_000, result.Attack+buff.Attack)
		result.Defense = min(1_000_000, result.Defense+buff.Defense)
	}
	return result
}
