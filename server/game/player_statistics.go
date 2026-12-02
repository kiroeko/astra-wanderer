package game

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type statisticScope struct {
	Event  string `json:"event"`
	Map    string `json:"map"`
	Source string `json:"source"`
}

func (scope statisticScope) valid() bool {
	switch scope.Event {
	case objectiveGuardDefeat, objectiveCollection, objectiveChest, objectiveWorldObject, objectiveQuest, objectiveDungeonClear:
		return (scope.Map == "" || keys.Valid(scope.Map, 64)) && (scope.Source == "" || keys.Valid(scope.Source, 64))
	}
	return false
}

type playerStatistic struct {
	statisticScope
	Total int64 `json:"total"`
}

type objectiveReader interface {
	questReader
	worldStateReader
}

// Count each authority event once per account. A global count and the
// applicable map/source counts can serve multiple independently authored goals.
func recordPlayerStatistic(ctx context.Context, tx *sql.Tx, event objectiveEvent) ([]string, error) {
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
	counters        map[statisticScope]int64
	playerLevel     int
	ownedCharacters int
}

func (s *Service) readObjectiveFacts(ctx context.Context, db objectiveReader, account string, rules objectiveCatalog) (objectiveFacts, error) {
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
		facts.counters = make(map[statisticScope]int64, len(events))
		for rows.Next() {
			var stat playerStatistic
			if err := rows.Scan(&stat.Event, &stat.Map, &stat.Source, &stat.Total); err != nil {
				return facts, err
			}
			facts.counters[stat.statisticScope] = stat.Total
		}
		if err := rows.Err(); err != nil {
			return facts, err
		}
	}
	if rules.tracksState(objectivePlayerLevel) {
		var experience int64
		var unlocked int
		if err := db.QueryRowContext(ctx, `SELECT player_experience,unlocked_world_level FROM player_saves WHERE account_id=$1`, account).
			Scan(&experience, &unlocked); err != nil {
			return facts, err
		}
		facts.playerLevel = s.progression.playerLevel(experience, unlocked)
	}
	if rules.tracksState(objectiveOwnedCharacters) {
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM characters WHERE account_id=$1`, account).Scan(&facts.ownedCharacters); err != nil {
			return facts, err
		}
	}
	return facts, nil
}

func (catalog objectiveCatalog) tracksState(stat string) bool {
	return slices.ContainsFunc(catalog, func(rule ObjectiveDefinition) bool { return rule.Stat == stat })
}

func (facts objectiveFacts) count(rule ObjectiveDefinition) int {
	switch rule.Stat {
	case objectivePlayerLevel:
		return min(rule.Target, facts.playerLevel)
	case objectiveOwnedCharacters:
		return min(rule.Target, facts.ownedCharacters)
	}
	return int(min(int64(rule.Target), facts.counters[statisticScope{rule.Event, rule.Map, rule.Source}]))
}
