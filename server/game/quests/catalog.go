package quests

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

// Definition describes content and participation rules. Each accepted
// quest has its own cursor and completion record in the player's save.
type Definition struct {
	Key              string         `json:"key"`
	Name             string         `json:"name"`
	Kind             string         `json:"kind"`
	AutoAccept       bool           `json:"auto_accept,omitempty"`
	Required         bool           `json:"required,omitempty"`
	Abandonable      bool           `json:"abandonable,omitempty"`
	LockTravel       bool           `json:"lock_travel,omitempty"`
	RoomVariant      string         `json:"room_variant,omitempty"`
	Appearance       string         `json:"appearance,omitempty"`
	Dungeon          *dungeons.Rule `json:"dungeon,omitempty"`
	PlayerXP         int64          `json:"player_xp,omitempty"`
	Requirements     *Requirements  `json:"requirements,omitempty"`
	Reward           *Reward        `json:"reward,omitempty"`
	Entry            *Entry         `json:"entry,omitempty"`
	Area             *Area          `json:"area,omitempty"`
	CompletionReturn *scene.Landing `json:"completion_return,omitempty"`
	Steps            []Step         `json:"steps"`
	UnlockWorlds     []string       `json:"unlock_worlds,omitempty"`
	UnlockGates      []GateUnlock   `json:"unlock_gates,omitempty"`
}

type Area struct {
	Mode   string                `json:"mode"`
	Bounds combat.ActivityBounds `json:"bounds"`
}

func (area Area) MotionBounds() *combat.ActivityBounds {
	bounds := area.Bounds
	return &bounds
}

type Step struct {
	Key           string                          `json:"key"`
	Text          string                          `json:"text"`
	Mode          string                          `json:"mode"`
	Scene         string                          `json:"scene,omitempty"`
	Dialogue      string                          `json:"dialogue,omitempty"`
	Reach         *Reach                          `json:"reach,omitempty"`
	Interaction   *exploration.DungeonInteraction `json:"interaction,omitempty"`
	DungeonClear  bool                            `json:"dungeon_clear,omitempty"`
	Defeats       int                             `json:"defeats,omitempty"`
	GuardSpawns   []string                        `json:"guard_spawns,omitempty"`
	StageGuards   []string                        `json:"stage_guard_spawns,omitempty"`
	WorldObjects  []string                        `json:"world_objects,omitempty"`
	RequiredItems []StepItem                      `json:"required_items,omitempty"`
}

type Reach struct {
	Position spatial.Point `json:"position"`
	Radius   int32         `json:"radius"`
}

type View struct {
	Definition
	Status            string         `json:"status"`
	Current           *Step          `json:"current,omitempty"`
	Playing           bool           `json:"playing,omitempty"`
	Attempt           int64          `json:"attempt,omitempty"`
	Count             int            `json:"count,omitempty"`
	WorldID           string         `json:"world_id,omitempty"`
	EntryAuthorized   bool           `json:"entry_authorized,omitempty"`
	BreakthroughLevel int            `json:"breakthrough_level,omitempty"`
	RewardReceipt     *RewardReceipt `json:"reward_receipt,omitempty"`
}

type Cursor struct {
	Key             string         `json:"quest_key"`
	Attempt         int64          `json:"-"`
	Step            string         `json:"step_key"`
	WorldID         string         `json:"-"`
	RetryRoom       string         `json:"-"`
	Entered         bool           `json:"entered"`
	EntryAuthorized bool           `json:"entry_authorized"`
	Completed       bool           `json:"completed"`
	Playing         bool           `json:"playing"`
	Origin          *scene.Landing `json:"origin,omitempty"`
	Count           int            `json:"count"`
	RewardReceipt   *RewardReceipt `json:"reward_receipt,omitempty"`
}

type Catalog []Definition

func Default(layout exploration.Layout, spawn spatial.Point) []Definition {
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
	quests := []Definition{{
		Key: "first-steps", Name: "新手教程", Kind: "main", AutoAccept: true, Required: true, PlayerXP: 20,
		Area:             &Area{Mode: layout.Key, Bounds: bounds},
		CompletionReturn: &scene.Landing{Mode: layout.Key, Position: netcode.SpatialPosition(target)},
		Steps: []Step{
			{Key: "opening", Text: "观看开场", Mode: layout.Key, Scene: "arrival", Dialogue: "arrival"},
			{Key: "waypoint", Text: "走到指引位置", Mode: layout.Key, Reach: &Reach{Position: target, Radius: 450}},
		},
	}}
	if layout.DungeonGuardCount() != 0 {
		quests = append(quests, Definition{Key: "local-patrol", Name: "林地巡查", Kind: "side", Abandonable: true,
			PlayerXP: 80,
			Entry:    &Entry{Trigger: EnterOnAccept},
			Steps:    []Step{{Key: "guards", Text: "在探索中击败十个守卫", Mode: layout.Key, Defeats: 10}}})
	}
	return quests
}

func (catalog Catalog) Find(key string) (Definition, bool) {
	index := slices.IndexFunc(catalog, func(quest Definition) bool { return quest.Key == key })
	if index == -1 {
		return Definition{}, false
	}
	return catalog[index], true
}

func (catalog Catalog) Entered(cursors map[string]Cursor) (Definition, bool) {
	if main, active := catalog.MainQuest(cursors); active {
		return main, true
	}
	for _, quest := range catalog {
		if quest.RestrictsActivity() && cursors[quest.Key].Entered {
			return quest, true
		}
	}
	return Definition{}, false
}

func (quest Definition) RestrictsActivity() bool {
	return quest.Required || quest.Area != nil || quest.LockTravel || quest.RoomVariant != ""
}

func (quest Definition) StepIndex(key string) int {
	return slices.IndexFunc(quest.Steps, func(step Step) bool { return step.Key == key })
}

func (quest Definition) IsVariantStep(cursor Cursor) bool {
	index := quest.StepIndex(cursor.Step)
	return index >= 0 && quest.RoomVariant != "" && quest.Steps[index].Mode == quest.RoomVariant
}

func (quest Definition) View(cursor Cursor) (View, error) {
	view := View{Definition: quest, Status: "available"}
	if cursor.Key == "" {
		return view, nil
	}
	view.Attempt = cursor.Attempt
	if cursor.Completed {
		view.Status = "completed"
		view.RewardReceipt = cursor.RewardReceipt
		return view, nil
	}
	index := quest.StepIndex(cursor.Step)
	if index == -1 {
		return View{}, fmt.Errorf("quest %q has unknown saved step %q: %w", quest.Key, cursor.Step, postgres.ErrConflict)
	}
	view.Status, view.Current, view.Playing, view.Count, view.WorldID = "accepted", &quest.Steps[index], cursor.Playing, cursor.Count, cursor.WorldID
	view.EntryAuthorized = cursor.EntryAuthorized
	if cursor.Entered {
		view.Status = "entered"
	}
	return view, nil
}

func (catalog Catalog) View(quest Definition, cursors map[string]Cursor) (View, error) {
	view, err := quest.View(cursors[quest.Key])
	if _, active := catalog.MainQuest(cursors); active && quest.Kind != "main" && view.Status == "entered" {
		view.Status = "paused"
	}
	return view, err
}

type RowsReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const questCursorColumns = "quest_key,attempt,step_key,COALESCE(world_id,''),COALESCE(retry_room_id,''),entered,entry_authorized,completed,playing,objective_count,reward_receipt,origin"

func scanQuestCursor(row interface{ Scan(...any) error }) (Cursor, error) {
	var cursor Cursor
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

func ReadCursor(ctx context.Context, db RowReader, account, key string) (Cursor, error) {
	return scanQuestCursor(db.QueryRowContext(ctx, `SELECT `+questCursorColumns+` FROM player_quests
		WHERE account_id=$1 AND quest_key=$2`, account, key))
}

func ReadCursors(ctx context.Context, db RowsReader, account string) (map[string]Cursor, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+questCursorColumns+`
		FROM player_quests WHERE account_id=$1`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cursors := make(map[string]Cursor)
	for rows.Next() {
		cursor, err := scanQuestCursor(rows)
		if err != nil {
			return nil, err
		}
		cursors[cursor.Key] = cursor
	}
	return cursors, rows.Err()
}

func AcceptTx(ctx context.Context, tx *sql.Tx, account string, quest Definition) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_quests (account_id, quest_key, step_key)
		VALUES ($1,$2,$3) ON CONFLICT (account_id, quest_key) DO NOTHING`, account, quest.Key, quest.Steps[0].Key)
	return err
}

func ParticipateTx(ctx context.Context, tx *sql.Tx, account, quest string, entered bool) error {
	result, err := tx.ExecContext(ctx, `UPDATE player_quests SET entered=$3,entry_authorized=$3,playing=playing AND $3,
		step_since=CASE WHEN $3 AND NOT entered THEN $4::timestamptz ELSE step_since END
		WHERE account_id=$1 AND quest_key=$2 AND NOT completed`, account, quest, entered, time.Now().UTC())
	return postgres.ChangedRevision(result, err)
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

func (quest Definition) validStepPoint(layout *exploration.Layout, point spatial.Point, radius int32) bool {
	area := quest.Area
	return radius > 0 && radius <= 5000 && layout.ValidDungeonPosition(point) &&
		(area == nil || area.Mode != layout.Key || area.Bounds.ContainsPosition(point.X, point.Y, point.Z))
}

func Clone(quests []Definition) Catalog {
	result := slices.Clone(quests)
	for i := range result {
		quest := &result[i]
		if quest.CompletionReturn != nil {
			landing := *quest.CompletionReturn
			quest.CompletionReturn = &landing
		}
		quest.Reward = quest.Reward.clone()
		quest.Dungeon = quest.Dungeon.Clone()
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

// Compile validates an authored replacement for the default quests.
// The first-release tutorial policy uses one mandatory quest in the start map.
func Compile(content []Definition, layouts map[string]*exploration.Layout, initial scene.Landing, inventory assets.InventoryRules) (Catalog, error) {
	if len(content) > 256 {
		return nil, fmt.Errorf("too many quest definitions")
	}
	catalog := Clone(content)
	seen := make(map[string]bool, len(content))
	variants := make(map[string]bool)
	required := 0
	for i := range catalog {
		quest := &catalog[i]
		if !keys.Valid(quest.Key, 64) || seen[quest.Key] || quest.Name == "" || len(quest.Name) > 192 || len(quest.Steps) == 0 || len(quest.Steps) > 64 ||
			quest.Kind != "main" && quest.Kind != "side" || quest.PlayerXP < 0 || quest.PlayerXP > exploration.MaxPlayerXPAward {
			return nil, fmt.Errorf("invalid quest definition %q", quest.Key)
		}
		seen[quest.Key] = true
		if quest.Reward != nil && !quest.Reward.valid() {
			return nil, fmt.Errorf("quest %q has an invalid reward", quest.Key)
		}
		if quest.Reward != nil && len(quest.Reward.Items) != 0 {
			if err := inventory.ValidateReward(assets.RewardBundle{Items: quest.Reward.Items}); err != nil {
				return nil, fmt.Errorf("quest %q reward: %w", quest.Key, err)
			}
		}
		if quest.Requirements != nil && (quest.AutoAccept || !quest.Requirements.valid()) {
			return nil, fmt.Errorf("quest %q has invalid unlock requirements", quest.Key)
		}
		if quest.Appearance != "" && !keys.Valid(quest.Appearance, 64) {
			return nil, fmt.Errorf("quest %q has an invalid appearance key", quest.Key)
		}
		if quest.RoomVariant != "" {
			layout := layouts[quest.RoomVariant]
			if quest.Required || layout == nil || layout.Parent != "" || quest.RoomVariant == initial.Mode || variants[quest.RoomVariant] {
				return nil, fmt.Errorf("quest %q needs a distinct top-level room variant", quest.Key)
			}
			variants[quest.RoomVariant] = true
			if _, found := RevivalBeacon(*quest, layout); !found {
				return nil, fmt.Errorf("quest %q requires a system-unlocked revival beacon in %q", quest.Key, layout.Key)
			}
		}
		if quest.Required {
			required++
			if !quest.AutoAccept || quest.Kind != "main" || quest.Abandonable || quest.Area == nil || quest.Area.Mode != initial.Mode ||
				!quest.Area.Bounds.ContainsPosition(initial.Position.X, initial.Position.Y, initial.Position.Z) {
				return nil, fmt.Errorf("required quest %q must start automatically within the starting map", quest.Key)
			}
			if quest.CompletionReturn == nil {
				quest.CompletionReturn = &scene.Landing{Mode: initial.Mode, Position: initial.Position}
			}
		}
		if landing := quest.CompletionReturn; landing != nil && (!landing.Valid(layouts) || !quest.Required && quest.RoomVariant == "") {
			return nil, fmt.Errorf("quest %q needs a valid permanent-map return location", quest.Key)
		}
		if quest.Area != nil {
			layout := layouts[quest.Area.Mode]
			bounds := quest.Area.Bounds
			if layout == nil || !validQuestBounds(layout, bounds) ||
				!slices.ContainsFunc(quest.Steps, func(step Step) bool { return step.Mode == quest.Area.Mode }) {
				return nil, fmt.Errorf("quest %q has an invalid activity area", quest.Key)
			}
		}
		if quest.Dungeon != nil && (quest.RoomVariant == "" || !quest.Steps[len(quest.Steps)-1].DungeonClear) {
			return nil, fmt.Errorf("quest %q needs a private dungeon map and final dungeon clear step", quest.Key)
		}
		if quest.Dungeon != nil && quest.Area != nil && quest.Area.Mode == quest.RoomVariant {
			spawn := layouts[quest.RoomVariant].DungeonSpawn()
			if !quest.Area.Bounds.ContainsPosition(spawn.X, spawn.Y, spawn.Z) {
				return nil, fmt.Errorf("quest %q dungeon spawn must be inside its activity area", quest.Key)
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
				quest.Required && step.Mode != initial.Mode ||
				quest.RoomVariant != "" && quest.Dungeon == nil && quest.RoomVariant != step.Mode ||
				quest.Dungeon != nil && (quest.RoomVariant == step.Mode) != step.DungeonClear ||
				kinds > 1 || kinds == 0 && len(step.RequiredItems) == 0 || len(step.GuardSpawns) != 0 && step.Defeats == 0 ||
				!validQuestStepItems(step.RequiredItems, inventory) {
				return nil, fmt.Errorf("quest %q has an invalid step %q", quest.Key, step.Key)
			}
			if !quest.Required && quest.RoomVariant != step.Mode && UsesLocalRevival(*quest, step.Mode) {
				if _, found := RevivalBeacon(*quest, layout); !found {
					return nil, fmt.Errorf("quest %q requires a system-unlocked revival beacon in the playable area of %q", quest.Key, step.Mode)
				}
			}
			steps[step.Key] = true
			if staged && (quest.RoomVariant == "" || quest.Dungeon != nil || !validGuardSpawnFilter(layout, step.StageGuards) ||
				step.Defeats > 0 && len(step.StageGuards) == 0 || !quest.GuardStage(step.Key, layout).ValidFor(layout.DungeonGuardCount())) {
				return nil, fmt.Errorf("quest %q has invalid stage guard spawns in %q", quest.Key, step.Key)
			}
			if step.Reach != nil {
				reach := step.Reach
				if step.Dialogue != "" || !quest.validStepPoint(layout, reach.Position, reach.Radius) {
					return nil, fmt.Errorf("quest %q has an invalid waypoint in %q", quest.Key, step.Key)
				}
			} else if step.Interaction != nil {
				at := step.Interaction
				if step.Dialogue != "" || !keys.Valid(at.Key, 64) || !quest.validStepPoint(layout, at.Position, at.Radius) {
					return nil, fmt.Errorf("quest %q has an invalid interaction goal in %q", quest.Key, step.Key)
				}
			} else if step.DungeonClear {
				if quest.Dungeon == nil || step.Dialogue != "" || index != len(quest.Steps)-1 {
					return nil, fmt.Errorf("quest %q has an invalid dungeon clear step %q", quest.Key, step.Key)
				}
			} else if step.Defeats != 0 {
				if step.Dialogue != "" || step.Defeats < 1 || step.Defeats > 10000 ||
					layout.DungeonGuardCount() == 0 || !validGuardSpawnFilter(layout, step.GuardSpawns) {
					return nil, fmt.Errorf("quest %q has an invalid defeat objective in %q", quest.Key, step.Key)
				}
				if staged && slices.ContainsFunc(step.GuardSpawns, func(key string) bool { return !slices.Contains(step.StageGuards, key) }) {
					return nil, fmt.Errorf("quest %q uses a defeat target outside stage %q", quest.Key, step.Key)
				}
			} else if len(step.WorldObjects) != 0 {
				if step.Dialogue != "" || !layout.ValidWorldObjectFilter(step.WorldObjects) {
					return nil, fmt.Errorf("quest %q has an invalid world object objective in %q", quest.Key, step.Key)
				}
			} else if kinds == 0 && step.Dialogue != "" || kinds == 1 && (!keys.Valid(step.Scene, 64) || !keys.Valid(step.Dialogue, 64)) {
				return nil, fmt.Errorf("quest %q has an invalid dialogue in %q", quest.Key, step.Key)
			}
		}
		if err := quest.ValidateEntry(layouts); err != nil {
			return nil, err
		}
	}
	if required != 1 {
		return nil, fmt.Errorf("exactly one required starting quest is needed")
	}
	for _, quest := range catalog {
		if landing := quest.CompletionReturn; landing != nil && variants[landing.Mode] {
			return nil, fmt.Errorf("quest %q cannot return to a private quest variant", quest.Key)
		}
	}
	return catalog, nil
}

type GateUnlock struct {
	World string `json:"world"`
	Map   string `json:"map"`
	Gate  string `json:"gate"`
}
