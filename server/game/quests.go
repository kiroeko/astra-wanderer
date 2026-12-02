package game

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

// QuestDefinition describes content and participation rules. Each accepted
// quest has its own cursor and completion record in the player's save.
type QuestDefinition struct {
	Key          string            `json:"key"`
	Name         string            `json:"name"`
	Kind         string            `json:"kind"`
	AutoAccept   bool              `json:"auto_accept,omitempty"`
	Required     bool              `json:"required,omitempty"`
	Abandonable  bool              `json:"abandonable,omitempty"`
	LockTravel   bool              `json:"lock_travel,omitempty"`
	RoomVariant  string            `json:"room_variant,omitempty"`
	Appearance   string            `json:"appearance,omitempty"`
	Replayable   bool              `json:"replayable,omitempty"`
	PlayerXP     int64             `json:"player_xp,omitempty"`
	Entry        *QuestEntry       `json:"entry,omitempty"`
	Area         *QuestArea        `json:"area,omitempty"`
	Steps        []QuestStep       `json:"steps"`
	UnlockWorlds []string          `json:"unlock_worlds,omitempty"`
	UnlockGates  []QuestGateUnlock `json:"unlock_gates,omitempty"`
}

type QuestArea struct {
	Mode   string           `json:"mode"`
	Bounds exploration.Rect `json:"bounds"`
}

func (area QuestArea) motionBounds() *combat.ActivityBounds {
	bounds := combat.ActivityBounds(area.Bounds)
	return &bounds
}

type QuestStep struct {
	Key          string      `json:"key"`
	Text         string      `json:"text"`
	Mode         string      `json:"mode"`
	Scene        string      `json:"scene,omitempty"`
	Dialogue     string      `json:"dialogue,omitempty"`
	Reach        *QuestReach `json:"reach,omitempty"`
	Defeats      int         `json:"defeats,omitempty"`
	GuardSpawns  []string    `json:"guard_spawns,omitempty"`
	StageGuards  []string    `json:"stage_guard_spawns,omitempty"`
	WorldObjects []string    `json:"world_objects,omitempty"`
}

type QuestReach struct {
	Position exploration.Point `json:"position"`
	Radius   int32             `json:"radius"`
}

type QuestView struct {
	QuestDefinition
	Status            string     `json:"status"`
	Current           *QuestStep `json:"current,omitempty"`
	Playing           bool       `json:"playing,omitempty"`
	CanReplay         bool       `json:"can_replay,omitempty"`
	Count             int        `json:"count,omitempty"`
	WorldID           string     `json:"world_id,omitempty"`
	EntryAuthorized   bool       `json:"entry_authorized,omitempty"`
	BreakthroughLevel int        `json:"breakthrough_level,omitempty"`
}

type questCursor struct {
	Key             string `json:"quest_key"`
	Step            string `json:"step_key"`
	WorldID         string `json:"-"`
	Entered         bool   `json:"entered"`
	EntryAuthorized bool   `json:"entry_authorized"`
	Completed       bool   `json:"completed"`
	Playing         bool   `json:"playing"`
	Count           int    `json:"count"`
}

type questCatalog []QuestDefinition

func defaultQuests(layout exploration.Layout, spawn exploration.Point) []QuestDefinition {
	bounds := exploration.Rect{
		Min: exploration.Point{X: max(layout.Bounds.Min.X, spawn.X-3600), Z: max(layout.Bounds.Min.Z, spawn.Z-3600)},
		Max: exploration.Point{X: min(layout.Bounds.Max.X, spawn.X+3600), Z: min(layout.Bounds.Max.Z, spawn.Z+3600)},
	}
	target := spawn
	// The default content works for custom starting maps too. Prefer a
	// distinct nearby waypoint where the tutorial can validate movement.
	for _, offset := range [][2]int32{{0, 1800}, {1800, 0}, {0, -1800}, {-1800, 0}} {
		candidate := exploration.Point{X: spawn.X + offset[0], Z: spawn.Z + offset[1]}
		if bounds.Contains(candidate) && layout.Walkable(candidate) {
			target = candidate
			break
		}
	}
	quests := []QuestDefinition{{
		Key: "first-steps", Name: "新手教程", Kind: "main", AutoAccept: true, Required: true, PlayerXP: 20,
		Area: &QuestArea{Mode: layout.Key, Bounds: bounds},
		Steps: []QuestStep{
			{Key: "opening", Text: "观看开场", Mode: layout.Key, Scene: "arrival", Dialogue: "arrival"},
			{Key: "waypoint", Text: "走到指引位置", Mode: layout.Key, Reach: &QuestReach{Position: target, Radius: 450}},
		},
	}}
	if len(layout.Guards) != 0 {
		quests = append(quests, QuestDefinition{Key: "local-patrol", Name: "林地巡查", Kind: "side", Abandonable: true,
			PlayerXP: 80,
			Entry:    &QuestEntry{Trigger: questEnterOnAccept},
			Steps:    []QuestStep{{Key: "guards", Text: "在探索中击败十个守卫", Mode: layout.Key, Defeats: 10}}})
	}
	return quests
}

func (catalog questCatalog) find(key string) (QuestDefinition, bool) {
	index := slices.IndexFunc(catalog, func(quest QuestDefinition) bool { return quest.Key == key })
	if index == -1 {
		return QuestDefinition{}, false
	}
	return catalog[index], true
}

func (catalog questCatalog) entered(cursors map[string]questCursor) (QuestDefinition, bool) {
	if main, active := catalog.mainQuest(cursors); active {
		return main, true
	}
	for _, quest := range catalog {
		if quest.restrictsActivity() && cursors[quest.Key].Entered {
			return quest, true
		}
	}
	return QuestDefinition{}, false
}

func (quest QuestDefinition) restrictsActivity() bool {
	return quest.Required || quest.Area != nil || quest.LockTravel || quest.RoomVariant != ""
}

func (quest QuestDefinition) stepIndex(key string) int {
	return slices.IndexFunc(quest.Steps, func(step QuestStep) bool { return step.Key == key })
}

func (quest QuestDefinition) view(cursor questCursor) (QuestView, error) {
	view := QuestView{QuestDefinition: quest, Status: "available"}
	if cursor.Key == "" {
		return view, nil
	}
	if cursor.Completed {
		view.Status, view.CanReplay = "completed", quest.Replayable
		return view, nil
	}
	index := quest.stepIndex(cursor.Step)
	if index == -1 {
		return QuestView{}, fmt.Errorf("quest %q has unknown saved step %q: %w", quest.Key, cursor.Step, postgres.ErrConflict)
	}
	view.Status, view.Current, view.Playing, view.Count, view.WorldID = "accepted", &quest.Steps[index], cursor.Playing, cursor.Count, cursor.WorldID
	view.EntryAuthorized = cursor.EntryAuthorized
	if cursor.Entered {
		view.Status = "entered"
	}
	return view, nil
}

func (catalog questCatalog) view(quest QuestDefinition, cursors map[string]questCursor) (QuestView, error) {
	view, err := quest.view(cursors[quest.Key])
	if _, active := catalog.mainQuest(cursors); active && quest.Kind != "main" && view.Status == "entered" {
		view.Status = "paused"
	}
	return view, err
}

type questReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readQuestCursors(ctx context.Context, db questReader, account string) (map[string]questCursor, error) {
	rows, err := db.QueryContext(ctx, `SELECT quest_key,step_key,COALESCE(world_id,''),entered,entry_authorized,completed,playing,objective_count
		FROM player_quests WHERE account_id=$1`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cursors := make(map[string]questCursor)
	for rows.Next() {
		var cursor questCursor
		if err := rows.Scan(&cursor.Key, &cursor.Step, &cursor.WorldID, &cursor.Entered, &cursor.EntryAuthorized, &cursor.Completed, &cursor.Playing, &cursor.Count); err != nil {
			return nil, err
		}
		cursors[cursor.Key] = cursor
	}
	return cursors, rows.Err()
}

func acceptQuest(ctx context.Context, tx *sql.Tx, account string, quest QuestDefinition) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_quests (account_id, quest_key, step_key)
		VALUES ($1,$2,$3) ON CONFLICT (account_id, quest_key) DO NOTHING`, account, quest.Key, quest.Steps[0].Key)
	return err
}

func setQuestParticipation(ctx context.Context, tx *sql.Tx, account, quest string, entered bool) error {
	result, err := tx.ExecContext(ctx, `UPDATE player_quests SET entered=$3,entry_authorized=$3,playing=playing AND $3,
		step_since=CASE WHEN $3 AND NOT entered THEN $4::timestamptz ELSE step_since END
		WHERE account_id=$1 AND quest_key=$2 AND NOT completed`, account, quest, entered, time.Now().UTC())
	return postgres.ChangedRevision(result, err)
}

// WithQuests validates and owns an authored replacement for the default quests.
// The first-release tutorial policy uses one mandatory quest in the start map.
func (start PlayerStart) WithQuests(content []QuestDefinition, layouts map[string]*exploration.Layout) (PlayerStart, error) {
	if len(content) == 0 {
		content = start.quests
	}
	if len(content) > 256 {
		return PlayerStart{}, fmt.Errorf("too many quest definitions")
	}
	start.quests = cloneQuests(content)
	seen := make(map[string]bool, len(content))
	variants := make(map[string]bool)
	required := 0
	for _, quest := range start.quests {
		if !keys.Valid(quest.Key, 64) || seen[quest.Key] || quest.Name == "" || len(quest.Name) > 192 || len(quest.Steps) == 0 || len(quest.Steps) > 64 ||
			quest.Kind != "main" && quest.Kind != "side" || quest.PlayerXP < 0 || quest.PlayerXP > exploration.MaxPlayerXPAward {
			return PlayerStart{}, fmt.Errorf("invalid quest definition %q", quest.Key)
		}
		seen[quest.Key] = true
		if quest.Appearance != "" && !keys.Valid(quest.Appearance, 64) {
			return PlayerStart{}, fmt.Errorf("quest %q has an invalid appearance key", quest.Key)
		}
		if quest.RoomVariant != "" {
			layout := layouts[quest.RoomVariant]
			if quest.Required || layout == nil || layout.Parent != "" || quest.RoomVariant == start.mode || variants[quest.RoomVariant] {
				return PlayerStart{}, fmt.Errorf("quest %q needs a distinct top-level room variant", quest.Key)
			}
			variants[quest.RoomVariant] = true
		}
		if quest.Required {
			required++
			if !quest.AutoAccept || quest.Kind != "main" || quest.Abandonable || quest.Area == nil || quest.Area.Mode != start.mode ||
				!quest.Area.Bounds.Contains(exploration.Point{X: start.position.X, Z: start.position.Z}) {
				return PlayerStart{}, fmt.Errorf("required quest %q must start automatically within the starting map", quest.Key)
			}
		}
		if quest.Area != nil {
			layout := layouts[quest.Area.Mode]
			bounds := quest.Area.Bounds
			if layout == nil || layout.Spatial != nil || !layout.Bounds.Contains(bounds.Min) || !layout.Bounds.Contains(bounds.Max) ||
				bounds.Min.X >= bounds.Max.X || bounds.Min.Z >= bounds.Max.Z {
				return PlayerStart{}, fmt.Errorf("quest %q has an invalid activity area", quest.Key)
			}
		}
		steps := make(map[string]bool, len(quest.Steps))
		staged := quest.usesGuardStages()
		for _, step := range quest.Steps {
			layout := layouts[step.Mode]
			kinds := 0
			for _, present := range []bool{step.Reach != nil, step.Scene != "", step.Defeats != 0, len(step.WorldObjects) != 0} {
				if present {
					kinds++
				}
			}
			if layout == nil || !keys.Valid(step.Key, 64) || steps[step.Key] || step.Text == "" || len(step.Text) > 512 ||
				quest.Area != nil && quest.Area.Mode != step.Mode ||
				quest.RoomVariant != "" && quest.RoomVariant != step.Mode ||
				kinds != 1 || len(step.GuardSpawns) != 0 && step.Defeats == 0 {
				return PlayerStart{}, fmt.Errorf("quest %q has an invalid step %q", quest.Key, step.Key)
			}
			steps[step.Key] = true
			if staged && (quest.RoomVariant == "" || layout.Spatial != nil || !validGuardSpawnFilter(layout, step.StageGuards) ||
				step.Defeats > 0 && len(step.StageGuards) == 0) {
				return PlayerStart{}, fmt.Errorf("quest %q has invalid stage guard spawns in %q", quest.Key, step.Key)
			}
			if step.Reach != nil {
				reach := step.Reach
				if step.Dialogue != "" || reach.Radius < 1 || reach.Radius > 5000 || layout.Spatial != nil || !layout.Walkable(reach.Position) ||
					quest.Area != nil && !quest.Area.Bounds.Contains(reach.Position) {
					return PlayerStart{}, fmt.Errorf("quest %q has an invalid waypoint in %q", quest.Key, step.Key)
				}
			} else if step.Defeats != 0 {
				if step.Dialogue != "" || step.Defeats < 1 || step.Defeats > 10000 || layout.Spatial != nil ||
					len(layout.Guards) == 0 || !validGuardSpawnFilter(layout, step.GuardSpawns) {
					return PlayerStart{}, fmt.Errorf("quest %q has an invalid defeat objective in %q", quest.Key, step.Key)
				}
				if staged && slices.ContainsFunc(step.GuardSpawns, func(key string) bool { return !slices.Contains(step.StageGuards, key) }) {
					return PlayerStart{}, fmt.Errorf("quest %q uses a defeat target outside stage %q", quest.Key, step.Key)
				}
			} else if len(step.WorldObjects) != 0 {
				if step.Dialogue != "" || !validWorldObjectFilter(layout, step.WorldObjects) {
					return PlayerStart{}, fmt.Errorf("quest %q has an invalid world object objective in %q", quest.Key, step.Key)
				}
			} else if !keys.Valid(step.Scene, 64) || !keys.Valid(step.Dialogue, 64) {
				return PlayerStart{}, fmt.Errorf("quest %q has an invalid dialogue in %q", quest.Key, step.Key)
			}
		}
		if err := quest.validateEntry(layouts); err != nil {
			return PlayerStart{}, err
		}
	}
	if required != 1 {
		return PlayerStart{}, fmt.Errorf("exactly one required starting quest is needed")
	}
	return start, nil
}

func cloneQuests(quests []QuestDefinition) questCatalog {
	result := slices.Clone(quests)
	for i := range result {
		quest := &result[i]
		if quest.Entry != nil {
			entry := *quest.Entry
			if entry.Location != nil {
				location := *entry.Location
				entry.Location = &location
			}
			quest.Entry = &entry
		}
		if quest.Area != nil {
			area := *quest.Area
			quest.Area = &area
		}
		quest.Steps = slices.Clone(quest.Steps)
		quest.UnlockWorlds = slices.Clone(quest.UnlockWorlds)
		quest.UnlockGates = slices.Clone(quest.UnlockGates)
		for j := range quest.Steps {
			quest.Steps[j].GuardSpawns = slices.Clone(quest.Steps[j].GuardSpawns)
			quest.Steps[j].StageGuards = slices.Clone(quest.Steps[j].StageGuards)
			quest.Steps[j].WorldObjects = slices.Clone(quest.Steps[j].WorldObjects)
			if quest.Steps[j].Reach != nil {
				reach := *quest.Steps[j].Reach
				quest.Steps[j].Reach = &reach
			}
		}
	}
	return result
}
