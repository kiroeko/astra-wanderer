package game

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

const (
	objectiveGuardDefeat = "guard_defeat"
	objectiveCollection  = "collection_claim"
	objectiveWorldObject = "world_object_activate"
	objectiveQuest       = "quest_complete"
	maxObjectiveTarget   = 10_000
)

type ObjectiveDefinition struct {
	Key      string     `json:"key"`
	Name     string     `json:"name"`
	Kind     string     `json:"kind"`
	Event    string     `json:"event"`
	Map      string     `json:"map,omitempty"`
	Source   string     `json:"source,omitempty"`
	Target   int        `json:"target"`
	StartsAt *time.Time `json:"starts_at,omitempty"`
	EndsAt   *time.Time `json:"ends_at,omitempty"`
}

type objectiveCatalog []ObjectiveDefinition

func (start PlayerStart) WithObjectives(definitions []ObjectiveDefinition, layouts map[string]*exploration.Layout) (PlayerStart, error) {
	if len(definitions) > 256 {
		return PlayerStart{}, fmt.Errorf("too many player objectives")
	}
	seen := make(map[string]bool, len(definitions))
	for _, rule := range definitions {
		if !keys.Valid(rule.Key, 64) || seen[rule.Key] || rule.Name == "" || len(rule.Name) > 192 ||
			rule.Kind != "battle_pass" && rule.Kind != "achievement" || rule.Target < 1 || rule.Target > maxObjectiveTarget ||
			rule.StartsAt != nil && rule.StartsAt.IsZero() || rule.EndsAt != nil && rule.EndsAt.IsZero() ||
			rule.StartsAt != nil && rule.EndsAt != nil && !rule.StartsAt.Before(*rule.EndsAt) {
			return PlayerStart{}, fmt.Errorf("invalid objective %q", rule.Key)
		}
		layout := layouts[rule.Map]
		if rule.Map != "" && layout == nil || !rule.validSource(layout, start.quests) {
			return PlayerStart{}, fmt.Errorf("invalid event or source for objective %q", rule.Key)
		}
		seen[rule.Key] = true
	}
	start.objectives = cloneObjectives(definitions)
	// All battle outcomes acquire progress rows in the same authored key order.
	slices.SortFunc(start.objectives, func(a, b ObjectiveDefinition) int { return cmp.Compare(a.Key, b.Key) })
	return start, nil
}

func (rule ObjectiveDefinition) validSource(layout *exploration.Layout, quests questCatalog) bool {
	switch rule.Event {
	case objectiveGuardDefeat:
		if layout != nil && (layout.Spatial != nil || layout.Drop == nil && len(layout.GuardSpawnKeys) == 0) {
			return false
		}
		return rule.Source == "" || layout != nil && slices.Contains(layout.GuardSpawnKeys, rule.Source)
	case objectiveCollection:
		if rule.Source == "" {
			return true
		}
		if layout != nil {
			_, found := layout.CollectionNode(rule.Source)
			return found
		}
	case objectiveWorldObject:
		return rule.Source == "" || layout != nil && validWorldObjectFilter(layout, []string{rule.Source})
	case objectiveQuest:
		if rule.Source == "" {
			return true
		}
		quest, found := quests.find(rule.Source)
		return found && (rule.Map == "" || quest.Steps[len(quest.Steps)-1].Mode == rule.Map)
	}
	return false
}

func validWorldObjectFilter(layout *exploration.Layout, sources []string) bool {
	seen := make(map[string]bool, len(sources))
	for _, source := range sources {
		if _, found := layout.WorldObject(source); !found || seen[source] {
			return false
		}
		seen[source] = true
	}
	return true
}

func cloneObjectives(definitions []ObjectiveDefinition) objectiveCatalog {
	result := slices.Clone(definitions)
	for i, rule := range result {
		if rule.StartsAt != nil {
			start := rule.StartsAt.UTC()
			result[i].StartsAt = &start
		}
		if rule.EndsAt != nil {
			end := rule.EndsAt.UTC()
			result[i].EndsAt = &end
		}
	}
	return result
}

type objectiveEvent struct {
	Kind, Map, Source, Key string
	At                     time.Time
	Account                string
	Characters             []string
}

func (rule ObjectiveDefinition) active(at time.Time) bool {
	return (rule.StartsAt == nil || !at.Before(*rule.StartsAt)) && (rule.EndsAt == nil || at.Before(*rule.EndsAt))
}

// record consumes trusted gameplay events. Progress and its deduplication
// receipt are written together; windows use the event's occurrence time.
func (catalog objectiveCatalog) record(ctx context.Context, tx *sql.Tx, event objectiveEvent) error {
	for _, rule := range catalog {
		if rule.Event != event.Kind || (rule.Map != "" && rule.Map != event.Map) || (rule.Source != "" && rule.Source != event.Source) ||
			!rule.active(event.At) {
			continue
		}
		_, err := tx.ExecContext(ctx, `WITH recipients AS (
			SELECT $1::varchar AS account_id WHERE $1 <> ''
			UNION SELECT account_id FROM characters WHERE id=ANY($2::varchar[])
		), new_events AS (
			INSERT INTO player_objective_events (account_id,objective_key,event_key)
			SELECT a.id,$3,$4 FROM recipients r JOIN accounts a ON a.id=r.account_id
			LEFT JOIN player_objective_progress p ON p.account_id=a.id AND p.objective_key=$3
			WHERE a.deletion_requested_at IS NULL AND COALESCE(p.progress,0)<$5
			ORDER BY a.id ON CONFLICT DO NOTHING RETURNING account_id
		) INSERT INTO player_objective_progress AS p (account_id,objective_key,progress,completed_at)
		SELECT account_id,$3,1,CASE WHEN $5=1 THEN statement_timestamp() END FROM new_events ORDER BY account_id
		ON CONFLICT (account_id,objective_key) DO UPDATE SET progress=p.progress+1,
			completed_at=CASE WHEN p.progress+1=$5 THEN statement_timestamp() END
		WHERE p.progress<$5`, event.Account, event.Characters, rule.Key, event.Key, rule.Target)
		if err != nil {
			return err
		}
	}
	return nil
}

type objectiveTally struct {
	Key         string     `json:"key"`
	Count       int        `json:"count"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

func readObjectiveTallies(ctx context.Context, db questReader, account string) ([]objectiveTally, error) {
	rows, err := db.QueryContext(ctx, `SELECT objective_key,progress,completed_at
		FROM player_objective_progress WHERE account_id=$1 ORDER BY objective_key`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []objectiveTally
	for rows.Next() {
		var tally objectiveTally
		if err := rows.Scan(&tally.Key, &tally.Count, &tally.CompletedAt); err != nil {
			return nil, err
		}
		result = append(result, tally)
	}
	return result, rows.Err()
}

func (s *Service) listPlayerObjectives(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	tallies, err := readObjectiveTallies(r.Context(), s.Store.DB(), user.ID)
	if err != nil {
		return err
	}
	progress := make(map[string]objectiveTally, len(tallies))
	for _, tally := range tallies {
		progress[tally.Key] = tally
	}
	type view struct {
		ObjectiveDefinition
		Count       int        `json:"count"`
		Active      bool       `json:"active"`
		CompletedAt *time.Time `json:"completed_at,omitempty"`
	}
	now := time.Now()
	views := make([]view, 0, len(s.objectives))
	for _, objective := range s.objectives {
		tally := progress[objective.Key]
		views = append(views, view{
			ObjectiveDefinition: objective, Count: tally.Count, Active: objective.active(now), CompletedAt: tally.CompletedAt,
		})
	}
	return httpjson.OK(w, views, nil)
}
