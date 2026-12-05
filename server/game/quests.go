package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

// QuestDefinition describes content and participation rules. Each accepted
// quest has its own cursor and completion record in the player's save.
type QuestDefinition struct {
	Key              string             `json:"key"`
	Name             string             `json:"name"`
	Kind             string             `json:"kind"`
	AutoAccept       bool               `json:"auto_accept,omitempty"`
	Required         bool               `json:"required,omitempty"`
	Abandonable      bool               `json:"abandonable,omitempty"`
	LockTravel       bool               `json:"lock_travel,omitempty"`
	RoomVariant      string             `json:"room_variant,omitempty"`
	Appearance       string             `json:"appearance,omitempty"`
	Dungeon          *DungeonRule       `json:"dungeon,omitempty"`
	PlayerXP         int64              `json:"player_xp,omitempty"`
	Requirements     *QuestRequirements `json:"requirements,omitempty"`
	Reward           *QuestReward       `json:"reward,omitempty"`
	Entry            *QuestEntry        `json:"entry,omitempty"`
	Area             *QuestArea         `json:"area,omitempty"`
	CompletionReturn *QuestLanding      `json:"completion_return,omitempty"`
	Steps            []QuestStep        `json:"steps"`
	UnlockWorlds     []string           `json:"unlock_worlds,omitempty"`
	UnlockGates      []QuestGateUnlock  `json:"unlock_gates,omitempty"`
}

type QuestArea struct {
	Mode   string                `json:"mode"`
	Bounds combat.ActivityBounds `json:"bounds"`
}

func (area QuestArea) motionBounds() *combat.ActivityBounds {
	bounds := area.Bounds
	return &bounds
}

type QuestStep struct {
	Key           string                          `json:"key"`
	Text          string                          `json:"text"`
	Mode          string                          `json:"mode"`
	Scene         string                          `json:"scene,omitempty"`
	Dialogue      string                          `json:"dialogue,omitempty"`
	Reach         *QuestReach                     `json:"reach,omitempty"`
	Interaction   *exploration.DungeonInteraction `json:"interaction,omitempty"`
	DungeonClear  bool                            `json:"dungeon_clear,omitempty"`
	Defeats       int                             `json:"defeats,omitempty"`
	GuardSpawns   []string                        `json:"guard_spawns,omitempty"`
	StageGuards   []string                        `json:"stage_guard_spawns,omitempty"`
	WorldObjects  []string                        `json:"world_objects,omitempty"`
	RequiredItems []QuestStepItem                 `json:"required_items,omitempty"`
}

type QuestReach struct {
	Position spatial.Point `json:"position"`
	Radius   int32         `json:"radius"`
}

type QuestView struct {
	QuestDefinition
	Status            string              `json:"status"`
	Current           *QuestStep          `json:"current,omitempty"`
	Playing           bool                `json:"playing,omitempty"`
	Attempt           int64               `json:"attempt,omitempty"`
	Count             int                 `json:"count,omitempty"`
	WorldID           string              `json:"world_id,omitempty"`
	EntryAuthorized   bool                `json:"entry_authorized,omitempty"`
	BreakthroughLevel int                 `json:"breakthrough_level,omitempty"`
	RewardReceipt     *QuestRewardReceipt `json:"reward_receipt,omitempty"`
}

type questCursor struct {
	Key             string              `json:"quest_key"`
	Attempt         int64               `json:"-"`
	Step            string              `json:"step_key"`
	WorldID         string              `json:"-"`
	RetryRoom       string              `json:"-"`
	Entered         bool                `json:"entered"`
	EntryAuthorized bool                `json:"entry_authorized"`
	Completed       bool                `json:"completed"`
	Playing         bool                `json:"playing"`
	Origin          *QuestLanding       `json:"origin,omitempty"`
	Count           int                 `json:"count"`
	RewardReceipt   *QuestRewardReceipt `json:"reward_receipt,omitempty"`
}

type questCatalog []QuestDefinition

func defaultQuests(layout exploration.Layout, spawn spatial.Point) []QuestDefinition {
	bounds := combat.ActivityBounds{
		Min: exploration.Point{X: max(layout.Bounds.Min.X, spawn.X-3600), Z: max(layout.Bounds.Min.Z, spawn.Z-3600)},
		Max: exploration.Point{X: min(layout.Bounds.Max.X, spawn.X+3600), Z: min(layout.Bounds.Max.Z, spawn.Z+3600)},
	}
	if layout.Spatial != nil {
		bounds.Min = combat.SpawnPosition{X: max(layout.Spatial.Bounds.Min.X, spawn.X-3600), Z: max(layout.Spatial.Bounds.Min.Z, spawn.Z-3600)}
		bounds.Max = combat.SpawnPosition{X: min(layout.Spatial.Bounds.Max.X, spawn.X+3600), Z: min(layout.Spatial.Bounds.Max.Z, spawn.Z+3600)}
		bounds.MinY = max(layout.Spatial.Bounds.Min.Y, spawn.Y-3600)
		bounds.MaxY = min(layout.Spatial.Bounds.Max.Y, spawn.Y+3600)
	}
	target := spawn
	// The default content works for custom starting maps too. Prefer a
	// distinct nearby waypoint where the tutorial can validate movement.
	for _, offset := range [][2]int32{{0, 1800}, {1800, 0}, {0, -1800}, {-1800, 0}} {
		candidate := spatial.Point{X: spawn.X + offset[0], Y: spawn.Y, Z: spawn.Z + offset[1]}
		if bounds.ContainsPosition(candidate.X, candidate.Y, candidate.Z) && layout.ValidDungeonPosition(candidate) {
			target = candidate
			break
		}
	}
	quests := []QuestDefinition{{
		Key: "first-steps", Name: "新手教程", Kind: "main", AutoAccept: true, Required: true, PlayerXP: 20,
		Area:             &QuestArea{Mode: layout.Key, Bounds: bounds},
		CompletionReturn: &QuestLanding{Mode: layout.Key, Position: netcode.SpatialPosition(target)},
		Steps: []QuestStep{
			{Key: "opening", Text: "观看开场", Mode: layout.Key, Scene: "arrival", Dialogue: "arrival"},
			{Key: "waypoint", Text: "走到指引位置", Mode: layout.Key, Reach: &QuestReach{Position: target, Radius: 450}},
		},
	}}
	if layout.DungeonGuardCount() != 0 {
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

func (quest QuestDefinition) isVariantStep(cursor questCursor) bool {
	index := quest.stepIndex(cursor.Step)
	return index >= 0 && quest.RoomVariant != "" && quest.Steps[index].Mode == quest.RoomVariant
}

func (quest QuestDefinition) view(cursor questCursor) (QuestView, error) {
	view := QuestView{QuestDefinition: quest, Status: "available"}
	if cursor.Key == "" {
		return view, nil
	}
	view.Attempt = cursor.Attempt
	if cursor.Completed {
		view.Status = "completed"
		view.RewardReceipt = cursor.RewardReceipt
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

const questCursorColumns = "quest_key,attempt,step_key,COALESCE(world_id,''),COALESCE(retry_room_id,''),entered,entry_authorized,completed,playing,objective_count,reward_receipt,origin"

func scanQuestCursor(row interface{ Scan(...any) error }) (questCursor, error) {
	var cursor questCursor
	var receipt, origin []byte
	err := row.Scan(&cursor.Key, &cursor.Attempt, &cursor.Step, &cursor.WorldID, &cursor.RetryRoom, &cursor.Entered, &cursor.EntryAuthorized,
		&cursor.Completed, &cursor.Playing, &cursor.Count, &receipt, &origin)
	if err == nil && len(receipt) != 0 {
		err = json.Unmarshal(receipt, &cursor.RewardReceipt)
	}
	if err == nil && len(origin) != 0 {
		err = json.Unmarshal(origin, &cursor.Origin)
	}
	return cursor, err
}

func readQuestCursor(ctx context.Context, db questRowReader, account, key string) (questCursor, error) {
	return scanQuestCursor(db.QueryRowContext(ctx, `SELECT `+questCursorColumns+` FROM player_quests
		WHERE account_id=$1 AND quest_key=$2`, account, key))
}

func readQuestCursors(ctx context.Context, db questReader, account string) (map[string]questCursor, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+questCursorColumns+`
		FROM player_quests WHERE account_id=$1`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cursors := make(map[string]questCursor)
	for rows.Next() {
		cursor, err := scanQuestCursor(rows)
		if err != nil {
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
	inventory := start.inventoryRules()
	for i := range start.quests {
		quest := &start.quests[i]
		if !keys.Valid(quest.Key, 64) || seen[quest.Key] || quest.Name == "" || len(quest.Name) > 192 || len(quest.Steps) == 0 || len(quest.Steps) > 64 ||
			quest.Kind != "main" && quest.Kind != "side" || quest.PlayerXP < 0 || quest.PlayerXP > exploration.MaxPlayerXPAward {
			return PlayerStart{}, fmt.Errorf("invalid quest definition %q", quest.Key)
		}
		seen[quest.Key] = true
		if quest.Reward != nil && !quest.Reward.valid() {
			return PlayerStart{}, fmt.Errorf("quest %q has an invalid reward", quest.Key)
		}
		if quest.Reward != nil && len(quest.Reward.Items) != 0 {
			if err := inventory.ValidateReward(assets.RewardBundle{Items: quest.Reward.Items}); err != nil {
				return PlayerStart{}, fmt.Errorf("quest %q reward: %w", quest.Key, err)
			}
		}
		if quest.Requirements != nil && (quest.AutoAccept || !quest.Requirements.valid()) {
			return PlayerStart{}, fmt.Errorf("quest %q has invalid unlock requirements", quest.Key)
		}
		if quest.Appearance != "" && !keys.Valid(quest.Appearance, 64) {
			return PlayerStart{}, fmt.Errorf("quest %q has an invalid appearance key", quest.Key)
		}
		if quest.RoomVariant != "" {
			layout := layouts[quest.RoomVariant]
			if quest.Required || layout == nil || layout.Parent != "" || quest.RoomVariant == start.mode || variants[quest.RoomVariant] {
				return PlayerStart{}, fmt.Errorf("quest %q needs a distinct top-level room variant", quest.Key)
			}
			variants[quest.RoomVariant] = true
			if _, found := questRevivalBeacon(*quest, layout); !found {
				return PlayerStart{}, fmt.Errorf("quest %q requires a system-unlocked revival beacon in %q", quest.Key, layout.Key)
			}
		}
		if quest.Required {
			required++
			if !quest.AutoAccept || quest.Kind != "main" || quest.Abandonable || quest.Area == nil || quest.Area.Mode != start.mode ||
				!quest.Area.Bounds.ContainsPosition(start.position.X, start.position.Y, start.position.Z) {
				return PlayerStart{}, fmt.Errorf("required quest %q must start automatically within the starting map", quest.Key)
			}
			if quest.CompletionReturn == nil {
				quest.CompletionReturn = &QuestLanding{Mode: start.mode, Position: start.position}
			}
		}
		if landing := quest.CompletionReturn; landing != nil && (!landing.valid(layouts) || !quest.Required && quest.RoomVariant == "") {
			return PlayerStart{}, fmt.Errorf("quest %q needs a valid permanent-map return location", quest.Key)
		}
		if quest.Area != nil {
			layout := layouts[quest.Area.Mode]
			bounds := quest.Area.Bounds
			if layout == nil || !validQuestBounds(layout, bounds) ||
				!slices.ContainsFunc(quest.Steps, func(step QuestStep) bool { return step.Mode == quest.Area.Mode }) {
				return PlayerStart{}, fmt.Errorf("quest %q has an invalid activity area", quest.Key)
			}
		}
		if quest.Dungeon != nil && (quest.RoomVariant == "" || !quest.Steps[len(quest.Steps)-1].DungeonClear) {
			return PlayerStart{}, fmt.Errorf("quest %q needs a private dungeon map and final dungeon clear step", quest.Key)
		}
		if quest.Dungeon != nil && quest.Area != nil && quest.Area.Mode == quest.RoomVariant {
			spawn := layouts[quest.RoomVariant].DungeonSpawn()
			if !quest.Area.Bounds.ContainsPosition(spawn.X, spawn.Y, spawn.Z) {
				return PlayerStart{}, fmt.Errorf("quest %q dungeon spawn must be inside its activity area", quest.Key)
			}
		}
		steps := make(map[string]bool, len(quest.Steps))
		staged := quest.usesGuardStages()
		for index, step := range quest.Steps {
			layout := layouts[step.Mode]
			kinds := 0
			for _, present := range []bool{step.Reach != nil, step.Scene != "", step.Defeats != 0, len(step.WorldObjects) != 0,
				step.Interaction != nil, step.DungeonClear} {
				if present {
					kinds++
				}
			}
			if layout == nil || !keys.Valid(step.Key, 64) || steps[step.Key] || step.Text == "" || len(step.Text) > 512 ||
				quest.Required && step.Mode != start.mode ||
				quest.RoomVariant != "" && quest.Dungeon == nil && quest.RoomVariant != step.Mode ||
				quest.Dungeon != nil && (quest.RoomVariant == step.Mode) != step.DungeonClear ||
				kinds > 1 || kinds == 0 && len(step.RequiredItems) == 0 || len(step.GuardSpawns) != 0 && step.Defeats == 0 ||
				!validQuestStepItems(step.RequiredItems, inventory) {
				return PlayerStart{}, fmt.Errorf("quest %q has an invalid step %q", quest.Key, step.Key)
			}
			if !quest.Required && quest.RoomVariant != step.Mode && questUsesLocalRevival(*quest, step.Mode) {
				if _, found := questRevivalBeacon(*quest, layout); !found {
					return PlayerStart{}, fmt.Errorf("quest %q requires a system-unlocked revival beacon in the playable area of %q", quest.Key, step.Mode)
				}
			}
			steps[step.Key] = true
			if staged && (quest.RoomVariant == "" || quest.Dungeon != nil || !validGuardSpawnFilter(layout, step.StageGuards) ||
				step.Defeats > 0 && len(step.StageGuards) == 0 || !quest.guardStage(step.Key, layout).ValidFor(layout.DungeonGuardCount())) {
				return PlayerStart{}, fmt.Errorf("quest %q has invalid stage guard spawns in %q", quest.Key, step.Key)
			}
			if step.Reach != nil {
				reach := step.Reach
				if step.Dialogue != "" || !quest.validStepPoint(layout, reach.Position, reach.Radius) {
					return PlayerStart{}, fmt.Errorf("quest %q has an invalid waypoint in %q", quest.Key, step.Key)
				}
			} else if step.Interaction != nil {
				at := step.Interaction
				if step.Dialogue != "" || !keys.Valid(at.Key, 64) || !quest.validStepPoint(layout, at.Position, at.Radius) {
					return PlayerStart{}, fmt.Errorf("quest %q has an invalid interaction goal in %q", quest.Key, step.Key)
				}
			} else if step.DungeonClear {
				if quest.Dungeon == nil || step.Dialogue != "" || index != len(quest.Steps)-1 {
					return PlayerStart{}, fmt.Errorf("quest %q has an invalid dungeon clear step %q", quest.Key, step.Key)
				}
			} else if step.Defeats != 0 {
				if step.Dialogue != "" || step.Defeats < 1 || step.Defeats > 10000 ||
					layout.DungeonGuardCount() == 0 || !validGuardSpawnFilter(layout, step.GuardSpawns) {
					return PlayerStart{}, fmt.Errorf("quest %q has an invalid defeat objective in %q", quest.Key, step.Key)
				}
				if staged && slices.ContainsFunc(step.GuardSpawns, func(key string) bool { return !slices.Contains(step.StageGuards, key) }) {
					return PlayerStart{}, fmt.Errorf("quest %q uses a defeat target outside stage %q", quest.Key, step.Key)
				}
			} else if len(step.WorldObjects) != 0 {
				if step.Dialogue != "" || !validWorldObjectFilter(layout, step.WorldObjects) {
					return PlayerStart{}, fmt.Errorf("quest %q has an invalid world object objective in %q", quest.Key, step.Key)
				}
			} else if kinds == 0 && step.Dialogue != "" || kinds == 1 && (!keys.Valid(step.Scene, 64) || !keys.Valid(step.Dialogue, 64)) {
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
	for _, quest := range start.quests {
		if landing := quest.CompletionReturn; landing != nil && variants[landing.Mode] {
			return PlayerStart{}, fmt.Errorf("quest %q cannot return to a private quest variant", quest.Key)
		}
	}
	return start, nil
}

func validQuestBounds(layout *exploration.Layout, bounds combat.ActivityBounds) bool {
	if !bounds.Valid() {
		return false
	}
	if layout.Spatial == nil {
		return !bounds.UsesHeight() && layout.Bounds.Contains(bounds.Min) && layout.Bounds.Contains(bounds.Max)
	}
	return bounds.UsesHeight() && layout.Spatial.Bounds.ContainsBox(spatial.Box{
		Min: spatial.Point{X: bounds.Min.X, Y: bounds.MinY, Z: bounds.Min.Z},
		Max: spatial.Point{X: bounds.Max.X, Y: bounds.MaxY, Z: bounds.Max.Z},
	})
}

func (quest QuestDefinition) validStepPoint(layout *exploration.Layout, point spatial.Point, radius int32) bool {
	area := quest.Area
	return radius > 0 && radius <= 5000 && layout.ValidDungeonPosition(point) &&
		(area == nil || area.Mode != layout.Key || area.Bounds.ContainsPosition(point.X, point.Y, point.Z))
}

func cloneQuests(quests []QuestDefinition) questCatalog {
	result := slices.Clone(quests)
	for i := range result {
		quest := &result[i]
		if quest.CompletionReturn != nil {
			landing := *quest.CompletionReturn
			quest.CompletionReturn = &landing
		}
		quest.Reward = quest.Reward.clone()
		quest.Dungeon = quest.Dungeon.clone()
		if quest.Requirements != nil {
			req := *quest.Requirements
			req.Regions = slices.Clone(req.Regions)
			quest.Requirements = &req
		}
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
			quest.Steps[j].RequiredItems = slices.Clone(quest.Steps[j].RequiredItems)
			if quest.Steps[j].Reach != nil {
				reach := *quest.Steps[j].Reach
				quest.Steps[j].Reach = &reach
			}
			if quest.Steps[j].Interaction != nil {
				interaction := *quest.Steps[j].Interaction
				quest.Steps[j].Interaction = &interaction
			}
		}
	}
	return result
}
