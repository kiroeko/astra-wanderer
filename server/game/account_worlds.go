package game

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type accountWorldExport struct {
	MainWorld
	Quest          string                        `json:"quest,omitempty"`
	Home           bool                          `json:"home,omitempty"`
	State          json.RawMessage               `json:"state"`
	VisitPolicy    worlds.VisitPolicy            `json:"visit_policy"`
	MapVisits      map[string]worlds.VisitPolicy `json:"map_visits,omitempty"`
	Furniture      []archivedHomeFurniture       `json:"furniture,omitempty"`
	RevivalVisits  []worldBeaconVisit            `json:"revival_visits"`
	Positions      []accountWorldPosition        `json:"positions"`
	Collections    []accountCollectionState      `json:"collections"`
	Mechanisms     []accountMechanismState       `json:"mechanisms,omitempty"`
	GuardRefreshes []guardRefresh                `json:"guard_refreshes"`
}

type accountWorldPosition struct {
	Character string                  `json:"character"`
	Map       string                  `json:"map"`
	Position  worlds.PersonalPosition `json:"position"`
}

type accountCollectionState struct {
	Map         string     `json:"map"`
	Node        string     `json:"node"`
	Generation  int64      `json:"generation"`
	AvailableAt *time.Time `json:"available_at"`
}

type accountMechanismState struct {
	Map         string    `json:"map"`
	Object      string    `json:"object"`
	ActivatedAt time.Time `json:"activated_at"`
}

func exportAccountWorlds(ctx context.Context, tx *sql.Tx, account string, rows, bytesLeft *int) ([]accountWorldExport, error) {
	payload, err := exportGameRows(ctx, tx, account, rows, bytesLeft, `SELECT w.id AS world_id, w.mode_key AS mode,
		COALESCE(q.quest_key,'') AS quest,home.world_id IS NOT NULL AS home,w.state_data AS state,w.visit_policy,
		COALESCE(beacon.map_key,'') AS revival_map,COALESCE(beacon.point_key,'') AS revival_point,
		COALESCE((SELECT json_object_agg(v.map_key,v.visit_policy) FROM personal_world_map_visits v
			WHERE v.world_id=w.id),'{}') AS map_visits,
		COALESCE((SELECT json_agg(json_build_object('map',f.map_key,'id',f.id,'item',f.item_key,
			'position',json_build_object('x',f.x,'z',f.z),'heading',f.heading) ORDER BY f.map_key,f.id)
			FROM home_furniture f WHERE f.world_id=w.id AND f.visit_handle IS NULL),'[]') AS furniture,
		COALESCE(safe.map_key,'') AS safe_map,
		json_build_object('x',COALESCE(safe.x,0),'y',COALESCE(safe.y,0),'z',COALESCE(safe.z,0)) AS safe_position,
		COALESCE((SELECT json_agg(json_build_object('map',r.map_key,'point',r.point_key,'visited_at',r.visited_at)
			ORDER BY r.map_key,r.point_key) FROM player_revival_visits r WHERE r.world_id=w.id AND r.account_id=$1),'[]') AS revival_visits,
		COALESCE((SELECT json_agg(json_build_object('character',p.character_id,'map',p.mode_key,
			'position',json_build_object('x',p.x,'y',p.y,'z',p.z)) ORDER BY p.character_id,p.mode_key)
			FROM personal_world_positions p JOIN characters c ON c.id=p.character_id
			WHERE p.world_id=w.id AND c.account_id=$1),'[]') AS positions,
		COALESCE((SELECT json_agg(json_build_object('map',k.map_key,'node',k.node_key,'generation',k.generation,
			'available_at',k.available_at) ORDER BY k.map_key,k.node_key)
			FROM exploration_collection_states k WHERE k.world_id=w.id),'[]') AS collections,
		COALESCE((SELECT json_agg(json_build_object('map',m.map_key,'object',m.object_key,'activated_at',m.activated_at)
			ORDER BY m.map_key,m.object_key) FROM expedition_object_states m WHERE m.world_id=w.id),'[]') AS mechanisms,
		COALESCE((SELECT json_agg(json_build_object('map',g.map_key,'spawn',g.spawn_key,
			'defeated_at',g.defeated_at,'ready_at',g.ready_at) ORDER BY g.map_key,g.spawn_key)
			FROM exploration_guard_refreshes g WHERE g.world_id=w.id AND g.ready_at > statement_timestamp()),'[]') AS guard_refreshes
		FROM world_states w LEFT JOIN player_main_worlds h ON h.world_id=w.id
		LEFT JOIN player_home_worlds home ON home.world_id=w.id
		LEFT JOIN player_world_safe_points safe ON safe.world_id=w.id AND safe.account_id=$1`+latestBeaconJoin+`
		LEFT JOIN player_quests q ON q.world_id=w.id AND q.account_id=$1
		WHERE w.owner_id=$1 AND w.retired_at IS NULL AND (h.world_id IS NOT NULL OR q.world_id IS NOT NULL OR home.world_id IS NOT NULL)
		ORDER BY w.mode_key`)
	if err != nil {
		return nil, err
	}
	var saved []accountWorldExport
	err = json.Unmarshal(payload, &saved)
	return saved, err
}

func validImportedWorlds(start PlayerStart, archive accountPlayerSaveExport, characters []string) bool {
	modes := make(map[string]bool, len(archive.Worlds))
	ids := make(map[string]bool, len(archive.Worlds))
	cursors := make(map[string]questCursor, len(archive.Quests))
	for _, quest := range archive.Quests {
		cursors[quest.Key] = quest
	}
	active, firstWorld := false, start.mode == ""
	for _, world := range archive.Worlds {
		state := bytes.TrimSpace(world.State)
		if !keys.Valid(world.ID, 64) || !keys.Valid(world.Mode, 64) || ids[world.ID] || modes[world.Mode] || !world.VisitPolicy.Valid() ||
			len(state) == 0 || state[0] != '{' || len(state) > netcode.MaxWorldStateBytes || !json.Valid(state) {
			return false
		}
		ids[world.ID], modes[world.Mode] = true, true
		if world.Home {
			if !start.homes[world.Mode] || world.Quest != "" || world.SafeMap != "" || len(world.RevivalVisits) != 0 ||
				len(world.GuardRefreshes) != 0 || world.ID == archive.WorldID {
				return false
			}
		} else if world.Quest == "" {
			if start.homes[world.Mode] {
				return false
			}
			if !keys.Valid(world.SafeMap, 64) || start.mode != "" && world.Mode != start.mode && start.worldPolicies[world.Mode].Lifetime != WorldPermanent {
				return false
			}
			firstWorld = firstWorld || world.Mode == start.mode
			active = active || world.ID == archive.WorldID && world.Mode == archive.WorldMode &&
				world.SafeMap == archive.SafeMap && world.SafePosition == archive.SafePosition && world.RevivalMap == archive.RevivalMap && world.RevivalPoint == archive.RevivalPoint
		} else {
			quest, known := start.quests.find(world.Quest)
			policy := start.worldPolicies[world.Mode]
			cursor, accepted := cursors[world.Quest]
			if !known || !accepted || cursor.Completed || quest.RoomVariant != world.Mode ||
				!policy.RecordChanges || policy.Lifetime != WorldTemporary || len(world.RevivalVisits) != 0 {
				return false
			}
		}
		if !validArchivedWorldProgress(world, characters) {
			return false
		}
		for key, policy := range world.MapVisits {
			if !world.Home || key != world.Mode || !policy.ValidForMap() {
				return false
			}
		}
		if !validArchivedHomeFurniture(start, world) {
			return false
		}
	}
	return active && firstWorld
}

func validArchivedWorldProgress(world accountWorldExport, characters []string) bool {
	if _, err := exploration.ReadRevivalUnlocks(world.State); err != nil {
		return false
	}
	points := make(map[[2]string]bool, len(world.RevivalVisits))
	mapCounts := make(map[string]int)
	var last worldBeaconVisit
	for _, point := range world.RevivalVisits {
		key := [2]string{point.Map, point.Point}
		mapCounts[point.Map]++
		if !keys.Valid(point.Map, 64) || !keys.Valid(point.Point, 64) || points[key] || mapCounts[point.Map] > 128 ||
			point.VisitedAt.IsZero() {
			return false
		}
		points[key] = true
		if point.VisitedAt.After(last.VisitedAt) || point.VisitedAt.Equal(last.VisitedAt) &&
			(point.Map < last.Map || point.Map == last.Map && point.Point < last.Point) {
			last = point
		}
	}
	if last.Map != world.RevivalMap || last.Point != world.RevivalPoint {
		return false
	}
	positions := make(map[[2]string]bool, len(world.Positions))
	for _, position := range world.Positions {
		key := [2]string{position.Character, position.Map}
		if !keys.Valid(position.Map, 64) || !slices.Contains(characters, position.Character) || positions[key] {
			return false
		}
		positions[key] = true
	}
	nodes := make(map[[2]string]bool, len(world.Collections))
	for _, node := range world.Collections {
		key := [2]string{node.Map, node.Node}
		if !keys.Valid(node.Map, 64) || !keys.Valid(node.Node, 64) || nodes[key] || node.Generation < 1 ||
			node.AvailableAt == nil && node.Generation != 1 || node.AvailableAt != nil && node.AvailableAt.IsZero() {
			return false
		}
		nodes[key] = true
	}
	mechanisms := make(map[[2]string]bool, len(world.Mechanisms))
	for _, state := range world.Mechanisms {
		key := [2]string{state.Map, state.Object}
		if !keys.Valid(state.Map, 64) || !keys.Valid(state.Object, 64) || state.ActivatedAt.IsZero() || mechanisms[key] {
			return false
		}
		mechanisms[key] = true
	}
	return validGuardRefreshes(world.GuardRefreshes, "", time.Time{})
}

func restoreAccountWorlds(ctx context.Context, tx *sql.Tx, account string, archive accountPlayerSaveExport, mapping map[string]string) (string, map[string]string, error) {
	var active string
	quests := make(map[string]string)
	for _, previous := range archive.Worlds {
		var saved worlds.Snapshot
		var err error
		if previous.Home {
			saved, err = openHomeWorldTx(ctx, tx, account, previous.Mode)
			if err == nil {
				saved, err = worlds.LockPersonalTx(ctx, tx, saved.ID)
			}
		} else if previous.Quest == "" {
			saved, err = unlockMainWorld(ctx, tx, account, previous.Mode, previous.SafePosition)
			if err == nil {
				saved, err = worlds.LockPersonalTx(ctx, tx, saved.ID)
			}
		} else {
			saved, err = worlds.LockOwnedTemporaryTx(ctx, tx, account, previous.Mode)
			if postgres.IsMissing(err) {
				saved, err = worlds.CreateTemporaryTx(ctx, tx, account, previous.Mode, previous.State)
			}
		}
		if err != nil {
			return "", nil, worlds.StateError(err)
		}
		mechanismsChanged, err := restoreMechanismsTx(ctx, tx, saved, previous.Mechanisms)
		if err != nil {
			return "", nil, err
		}
		if mechanismsChanged || !bytes.Equal(saved.Data, previous.State) {
			if _, err := worlds.SaveTx(ctx, tx, saved, previous.State); err != nil {
				return "", nil, worlds.StateError(err)
			}
		}
		if err := restoreArchivedWorldProgress(ctx, tx, account, saved.ID, previous, mapping); err != nil {
			return "", nil, err
		}
		if previous.ID == archive.WorldID {
			active = saved.ID
		}
		if previous.Quest != "" {
			quests[previous.Quest] = saved.ID
		}
	}
	old, err := readQuestCursors(ctx, tx, account)
	if err != nil {
		return "", nil, err
	}
	for _, cursor := range old {
		if cursor.WorldID != "" && cursor.WorldID != quests[cursor.Key] {
			if err := retireQuestWorld(ctx, tx, account, cursor); err != nil {
				return "", nil, err
			}
		}
	}
	return active, quests, nil
}

func restoreArchivedWorldProgress(ctx context.Context, tx *sql.Tx, account, world string, previous accountWorldExport, mapping map[string]string) error {
	if previous.Home {
		if err := restoreMapVisitPolicies(ctx, tx, world, account, previous.MapVisits); err != nil {
			return err
		}
		if err := restoreHomeFurniture(ctx, tx, world, previous.Furniture); err != nil {
			return err
		}
	} else if previous.Quest == "" {
		if _, err := admission.SetVisitPolicyTx(ctx, tx, world, account, previous.VisitPolicy); err != nil {
			return err
		}
		if err := writeWorldSafePoint(ctx, tx, world, account, previous.SafeMap, previous.SafePosition); err != nil {
			return err
		}
		for _, point := range previous.RevivalVisits {
			if err := upsertWorldBeacon(ctx, tx, world, account, point); err != nil {
				return err
			}
		}
	}
	for _, position := range previous.Positions {
		character := mapping[position.Character]
		if character == "" {
			return postgres.ErrInvalid
		}
		if err := worlds.WritePersonalPosition(ctx, tx, world, character, position.Map, position.Position); err != nil {
			return err
		}
	}
	for _, node := range previous.Collections {
		if _, err := tx.ExecContext(ctx, `INSERT INTO exploration_collection_states AS site
			(world_id,map_key,node_key,generation,available_at) VALUES ($1,$2,$3,$4,$5)
			ON CONFLICT (world_id,map_key,node_key) DO UPDATE SET generation=EXCLUDED.generation, available_at=EXCLUDED.available_at
			WHERE site.available_at IS NOT NULL AND EXCLUDED.available_at IS NOT NULL
			  AND (site.generation,site.available_at) < (EXCLUDED.generation,EXCLUDED.available_at)`,
			world, node.Map, node.Node, node.Generation, node.AvailableAt); err != nil {
			return err
		}
	}
	return writeGuardRefreshes(ctx, tx, world, previous.GuardRefreshes)
}

func restoreMapVisitPolicies(ctx context.Context, tx *sql.Tx, world, account string, saved map[string]worlds.VisitPolicy) error {
	policies := make(map[string]worlds.VisitPolicy, len(saved))
	rows, err := tx.QueryContext(ctx, `SELECT map_key FROM personal_world_map_visits WHERE world_id=$1`, world)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var mapKey string
		if err := rows.Scan(&mapKey); err != nil {
			return err
		}
		policies[mapKey] = worlds.VisitsClosed
	}
	if err := rows.Err(); err != nil {
		return err
	}
	maps.Copy(policies, saved)
	for _, key := range slices.Sorted(maps.Keys(policies)) {
		if _, err := admission.SetMapVisitPolicyTx(ctx, tx, world, account, key, policies[key]); err != nil {
			return err
		}
	}
	return nil
}
