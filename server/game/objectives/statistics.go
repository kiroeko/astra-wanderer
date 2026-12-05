package objectives

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type Scope struct {
	Event  string `json:"event"`
	Map    string `json:"map"`
	Source string `json:"source"`
}

func (scope Scope) valid() bool {
	switch scope.Event {
	case GuardDefeat, Collection, Chest, WorldObject, QuestCompleted, DungeonCleared:
		return (scope.Map == "" || keys.Valid(scope.Map, 64)) && (scope.Source == "" || keys.Valid(scope.Source, 64))
	}
	return false
}

type Statistic struct {
	Scope
	Total int64 `json:"total"`
}

type RowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type queryReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type objectiveReader interface {
	RowReader
	queryReader
}

type ReadState func(ctx context.Context, db RowReader, account, stat string) (int, error)

// Count each authority event once per account. A global count and the
// applicable map/source counts can serve multiple independently authored goals.
func recordPlayerStatistic(ctx context.Context, tx *sql.Tx, event Event) ([]string, error) {
	if event.Account == "" && len(event.Characters) == 0 {
		return nil, nil
	}
	digest := sha256.Sum256([]byte(event.Key))
	rows, err := tx.QueryContext(ctx, `WITH recipients AS (
		SELECT $1::varchar AS account_id WHERE $1 <> ''
		UNION SELECT account_id FROM characters WHERE id=ANY($2::varchar[])
	), accepted AS (
		INSERT INTO player_stat_events (account_id,event_kind,event_digest)
		SELECT a.id,$3,$4 FROM recipients r JOIN accounts a ON a.id=r.account_id
		WHERE a.deletion_requested_at IS NULL ORDER BY a.id
		ON CONFLICT DO NOTHING RETURNING account_id
	), scopes AS (
		SELECT DISTINCT map_key,source_key FROM (VALUES
			(''::varchar,''::varchar),($5,''),('', $6),($5,$6)
		) AS scope(map_key,source_key)
	), advanced AS (
		INSERT INTO player_stat_counts AS s (account_id,event_kind,map_key,source_key,total)
		SELECT a.account_id,$3,scope.map_key,scope.source_key,1 FROM accepted a CROSS JOIN scopes scope
		ORDER BY a.account_id,scope.map_key,scope.source_key
		ON CONFLICT (account_id,event_kind,map_key,source_key) DO UPDATE
		SET total=CASE WHEN s.total<9223372036854775807 THEN s.total+1 ELSE s.total END
		RETURNING account_id
	) SELECT DISTINCT account_id FROM advanced ORDER BY account_id`,
		event.Account, event.Characters, event.Kind, digest[:], event.Map, event.Source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var credited []string
	for rows.Next() {
		var account string
		if err := rows.Scan(&account); err != nil {
			return nil, err
		}
		credited = append(credited, account)
	}
	return credited, rows.Err()
}

type objectiveFacts struct {
	counters        map[Scope]int64
	playerLevel     int
	ownedCharacters int
}

func readObjectiveFacts(ctx context.Context, db objectiveReader, account string, rules []Definition, state ReadState) (objectiveFacts, error) {
	var facts objectiveFacts
	var events, maps, sources []string
	for _, rule := range rules {
		if rule.usesLifetimeCount() {
			events, maps, sources = append(events, rule.Event), append(maps, rule.Map), append(sources, rule.Source)
		}
	}
	if len(events) != 0 {
		rows, err := db.QueryContext(ctx, `SELECT s.event_kind,s.map_key,s.source_key,s.total FROM player_stat_counts s
			JOIN unnest($2::varchar[],$3::varchar[],$4::varchar[]) AS wanted(event_kind,map_key,source_key)
			USING (event_kind,map_key,source_key) WHERE s.account_id=$1`, account, events, maps, sources)
		if err != nil {
			return facts, err
		}
		defer rows.Close()
		facts.counters = make(map[Scope]int64, len(events))
		for rows.Next() {
			var stat Statistic
			if err := rows.Scan(&stat.Event, &stat.Map, &stat.Source, &stat.Total); err != nil {
				return facts, err
			}
			facts.counters[stat.Scope] = stat.Total
		}
		if err := rows.Err(); err != nil {
			return facts, err
		}
	}
	catalog := Catalog{definitions: rules}
	if catalog.TracksState(PlayerLevel) || slices.ContainsFunc(rules, func(rule Definition) bool { return rule.MinPlayerLevel > 1 }) {
		value, err := state(ctx, db, account, PlayerLevel)
		if err != nil {
			return facts, err
		}
		facts.playerLevel = value
	}
	if catalog.TracksState(OwnedCharacters) {
		value, err := state(ctx, db, account, OwnedCharacters)
		if err != nil {
			return facts, err
		}
		facts.ownedCharacters = value
	}
	return facts, nil
}

func (catalog Catalog) TracksState(stat string) bool {
	return slices.ContainsFunc(catalog.definitions, func(rule Definition) bool { return rule.Stat == stat })
}

func (facts objectiveFacts) count(rule Definition) int {
	switch rule.Stat {
	case PlayerLevel:
		return min(rule.Target, facts.playerLevel)
	case OwnedCharacters:
		return min(rule.Target, facts.ownedCharacters)
	}
	return int(min(int64(rule.Target), facts.counters[Scope{rule.Event, rule.Map, rule.Source}]))
}
