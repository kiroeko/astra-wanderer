package game

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

var errCollectionUnavailable = &httpapi.HTTPError{
	Status: http.StatusConflict, Code: "collection_unavailable",
	Message: "collection generation is unavailable",
}

var errCollectionLocked = &httpapi.HTTPError{
	Status: http.StatusConflict, Code: "collection_locked",
	Message: "the world requirements for this collection are not yet met",
}

var errCollectionSkill = &httpapi.HTTPError{
	Status: http.StatusConflict, Code: "collection_exploration_skill_required",
	Message: "the currently controlled character needs the required exploration skill",
}

type CollectionNodeView struct {
	Key           string            `json:"key"`
	Name          string            `json:"name"`
	Kind          string            `json:"kind"`
	Position      exploration.Point `json:"position"`
	Height        int32             `json:"height,omitempty"`
	Radius        int32             `json:"radius"`
	Generation    int64             `json:"generation"`
	Ready         bool              `json:"ready"`
	Locked        bool              `json:"locked"`
	RequiredSkill string            `json:"requires_exploration_skill,omitempty"`
	PreviewItem   assets.ItemStack  `json:"preview_item"`
	AvailableAt   *time.Time        `json:"available_at,omitempty"`
}

type CollectionReceipt struct {
	ID          string              `json:"id"`
	Node        string              `json:"node"`
	Generation  int64               `json:"generation"`
	Item        assets.ItemStack    `json:"item"`
	Progress    ExplorationProgress `json:"progress"`
	AvailableAt *time.Time          `json:"available_at,omitempty"`
	Delivery    *assets.Delivery    `json:"delivery,omitempty"`
}

func (s *Service) nearbyCollections(ctx context.Context, place lootLocation, profile characters.Profile) ([]CollectionNodeView, error) {
	nodes := s.layouts[place.mapKey].CollectionNodesInView(place.member.Actor)
	views := make([]CollectionNodeView, len(nodes))
	if len(nodes) == 0 {
		return views, nil
	}
	var opened map[string]bool
	if slices.ContainsFunc(nodes, func(node exploration.CollectionNode) bool { return node.RequiresMechanism != "" }) {
		var err error
		opened, err = readOpenMechanisms(ctx, s.Store.DB(), place.worldID, place.mapKey)
		if err != nil {
			return nil, err
		}
	}
	keys := make([]string, 0, len(nodes))
	guards := make([]string, 0, len(nodes))
	indices := make(map[string]int, len(nodes))
	for index, node := range nodes {
		keys = append(keys, node.Key)
		guards = append(guards, node.RequiresGuard)
		indices[node.Key] = index
		locked := node.RequiresMechanism != "" && !opened[node.RequiresMechanism] ||
			!s.canUseExplorationSkill(place, node.RequiresExplorationSkill)
		views[index] = CollectionNodeView{Key: node.Key, Name: node.Name, Kind: node.Kind, Position: node.Position, Height: node.Height,
			Radius: node.Radius, Generation: 1, Ready: !locked, Locked: locked, RequiredSkill: node.RequiresExplorationSkill,
			PreviewItem: assets.ItemStack{Key: node.Reward.Item, Quantity: node.Reward.Quantity}}
	}
	rows, err := s.Store.DB().QueryContext(ctx, `SELECT keys.key, COALESCE(state.generation,0), state.available_at,
		COALESCE(state.available_at <= statement_timestamp(), FALSE), w.owner_id = $4,
		keys.guard='' OR EXISTS (SELECT 1 FROM exploration_guard_refreshes g
			WHERE g.world_id=w.id AND g.map_key=$2 AND g.spawn_key=keys.guard)
		FROM world_states w CROSS JOIN unnest($3::varchar[],$5::varchar[]) keys(key,guard)
		LEFT JOIN exploration_collection_states state ON state.world_id=w.id AND state.map_key=$2 AND state.node_key=keys.key
		WHERE w.id=$1 AND w.personal AND w.retired_at IS NULL`, place.worldID, place.mapKey, keys, profile.AccountID, guards)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := 0
	for rows.Next() {
		var key string
		var generation int64
		var available sql.NullTime
		var ready, owner, defeated bool
		if err := rows.Scan(&key, &generation, &available, &ready, &owner, &defeated); err != nil {
			return nil, err
		}
		found++
		view := &views[indices[key]]
		if !defeated {
			view.Locked, view.Ready = true, false
		}
		if view.Kind == exploration.CollectionChest && (!owner || generation != 0) {
			view.Key = ""
			continue
		}
		if generation == 0 {
			continue
		}
		view.Generation, view.Ready = generation, false
		if generation < math.MaxInt64 {
			view.Generation++
			view.Ready = view.Kind == exploration.CollectionGather && ready && !view.Locked
		}
		view.AvailableAt = collectionTime(available)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if found == 0 {
		return nil, postgres.ErrNotFound
	}
	return slices.DeleteFunc(views, func(view CollectionNodeView) bool { return view.Key == "" }), nil
}

func (s *Service) canUseExplorationSkill(place lootLocation, skill string) bool {
	if skill == "" {
		return true
	}
	actor := place.member.Actor
	view := combat.ReadView(actor)
	template, found := s.templates.lookup(view.GetCharacterTemplate())
	return found && s.layouts[place.mapKey].ActorCanInteract(actor) && template.ExplorationSkill.Key == skill
}

func collectionTime(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	instant := value.Time.UTC()
	return &instant
}

func (s *Service) claimCollection(ctx context.Context, room string, caller identity.Identity, character, key string, generation int64) (CollectionReceipt, error) {
	var receipt CollectionReceipt
	var awardsExperience bool
	err := s.Exploration.WithMember(room, caller, character, func(member ExplorationSeat) error {
		place, grid, err := s.lootInteraction(member)
		if err != nil {
			return err
		}
		if place.worldID == "" {
			return postgres.ErrNotFound
		}
		layout := s.layouts[place.mapKey]
		node, found := layout.CollectionNode(key)
		if !found {
			return postgres.ErrNotFound
		}
		awardsExperience = node.PlayerXP > 0
		var catalog *exploration.CollisionCatalog
		if layout.Spatial == nil {
			catalog, err = layout.CollisionCatalog()
			if err != nil {
				return err
			}
		}
		actor := place.member.Actor
		inRange := grid.InView(actor, actor.Space, node.Position.X, node.Position.Z) &&
			layout.CanInteractAt(actor, node.SpatialPoint(), node.Radius)
		receipt, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (CollectionReceipt, error) {
			profile, err := member.LockCharacter(ctx, tx)
			if err != nil {
				return CollectionReceipt{}, err
			}
			var opened map[string]bool
			if node.RequiresMechanism != "" || catalog != nil && catalog.HasPuzzleDoors() || layout.HasSpatialDoors() {
				opened, err = readOpenMechanisms(ctx, tx, place.worldID, place.mapKey)
				if err != nil {
					return CollectionReceipt{}, err
				}
			}
			reachable := inRange && (catalog == nil ||
				catalog.InteractionSegmentClear(exploration.Point{X: actor.X, Z: actor.Z}, node.Position, opened))
			if reachable && layout.Spatial != nil {
				reachable = layout.SpatialInteractionClear(spatial.Point{X: actor.X, Y: actor.Y, Z: actor.Z}, node.SpatialPoint(), opened)
			}
			return s.claimCollectionTx(ctx, tx, place, profile, node, generation, reachable, opened)
		})
		return err
	})
	if err == nil && awardsExperience {
		s.publishWorldCombatRank(ctx, caller.ID)
	}
	return receipt, err
}

func (s *Service) claimCollectionTx(ctx context.Context, tx *sql.Tx, place lootLocation, profile characters.Profile, node exploration.CollectionNode,
	generation int64, reachable bool, opened map[string]bool) (CollectionReceipt, error) {
	if generation < 1 {
		return CollectionReceipt{}, postgres.ErrInvalid
	}
	if node.Kind == exploration.CollectionChest {
		var owner bool
		if err := tx.QueryRowContext(ctx, `SELECT owner_id=$2 FROM world_states WHERE id=$1`, place.worldID, profile.AccountID).Scan(&owner); err != nil {
			return CollectionReceipt{}, err
		}
		if !owner {
			return CollectionReceipt{}, identity.ErrForbidden
		}
	}
	character := profile.ID
	const nodeReceipt = ` WHERE world_id = $1 AND map_key = $2 AND character_id = $3 AND node_key = $4`
	args := []any{place.worldID, place.mapKey, character, node.Key}
	receipt := CollectionReceipt{Node: node.Key, Generation: generation}
	var available sql.NullTime
	var deliveryJSON []byte
	err := tx.QueryRowContext(ctx, `SELECT id, item_key, quantity, level_after, experience_after, available_at,delivery
		FROM exploration_collection_receipts`+nodeReceipt+` AND generation = $5`, append(args, generation)...).
		Scan(&receipt.ID, &receipt.Item.Key, &receipt.Item.Quantity, &receipt.Progress.Level, &receipt.Progress.Experience, &available, &deliveryJSON)
	if !postgres.IsMissing(err) {
		receipt.AvailableAt = collectionTime(available)
		if err == nil && deliveryJSON != nil {
			err = json.Unmarshal(deliveryJSON, &receipt.Delivery)
		}
		return receipt, err
	}
	if node.RequiresMechanism != "" && !opened[node.RequiresMechanism] {
		return CollectionReceipt{}, errCollectionLocked
	}
	if node.RequiresGuard != "" {
		var defeated bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM exploration_guard_refreshes
			WHERE world_id=$1 AND map_key=$2 AND spawn_key=$3)`, place.worldID, place.mapKey, node.RequiresGuard).Scan(&defeated)
		if err != nil {
			return CollectionReceipt{}, err
		}
		if !defeated {
			return CollectionReceipt{}, errCollectionLocked
		}
	}
	if !s.canUseExplorationSkill(place, node.RequiresExplorationSkill) {
		return CollectionReceipt{}, errCollectionSkill
	}
	if !reachable {
		return CollectionReceipt{}, errInteractionOutOfRange
	}
	// Competing characters contend on the same site's generation. The state
	// advances only when its award and receipt also commit.
	var claimedAt time.Time
	err = tx.QueryRowContext(ctx, `INSERT INTO exploration_collection_states AS site
		(world_id,map_key,node_key,generation,available_at)
		SELECT $1::varchar,$2::varchar,$3::varchar,$4::bigint,
			CASE WHEN $5::integer>0 THEN statement_timestamp()+make_interval(secs => $5::integer) END
		WHERE $4=1 OR ($5>0 AND EXISTS (SELECT 1 FROM exploration_collection_states
			WHERE world_id=$1 AND map_key=$2 AND node_key=$3))
		ON CONFLICT (world_id,map_key,node_key) DO UPDATE SET
			generation=EXCLUDED.generation, available_at=EXCLUDED.available_at
		WHERE $5>0 AND site.generation=EXCLUDED.generation-1 AND site.available_at<=statement_timestamp()
		RETURNING statement_timestamp(), available_at`,
		place.worldID, place.mapKey, node.Key, generation, node.RespawnSeconds).Scan(&claimedAt, &available)
	if postgres.IsMissing(err) {
		return CollectionReceipt{}, errCollectionUnavailable
	}
	if err != nil {
		return CollectionReceipt{}, err
	}
	receipt.Progress, err = readProgress(profile)
	if err != nil {
		return CollectionReceipt{}, err
	}
	key := fmt.Sprintf("collection/%s/%s/%s/%s/%d", place.worldID, place.mapKey, character, node.Key, generation)
	digest := sha256.Sum256([]byte(key))
	receipt.ID = hex.EncodeToString(digest[:])
	receipt.Item = assets.ItemStack{Key: node.Reward.Item, Quantity: node.Reward.Quantity}
	if node.Kind == exploration.CollectionChest {
		writer, err := assets.LockCharacterTx(ctx, tx, profile.ID)
		if err != nil {
			return CollectionReceipt{}, err
		}
		credits, err := s.applyPlayerExperience(ctx, tx, profile.AccountID, node.PlayerXP, 0)
		if err != nil {
			return CollectionReceipt{}, err
		}
		delivery, err := writer.Deliver(ctx, assets.GoldCurrency, "collection", receipt.ID,
			assets.RewardBundle{Items: []assets.ItemStack{receipt.Item}, Currencies: credits})
		if err != nil {
			return CollectionReceipt{}, err
		}
		receipt.Delivery = &delivery
		deliveryJSON, err = json.Marshal(delivery)
		if err != nil {
			return CollectionReceipt{}, err
		}
	} else {
		if err := awardExplorationItem(ctx, tx, profile.ID, "collection", receipt.ID, receipt.Item); err != nil {
			return CollectionReceipt{}, err
		}
		if err := s.awardPlayerExperience(ctx, tx, profile.AccountID, "collection/"+receipt.ID, node.PlayerXP); err != nil {
			return CollectionReceipt{}, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO exploration_collection_receipts
		(world_id, map_key, character_id, node_key, generation, id, item_key, quantity, level_after, experience_after, claimed_at, available_at,delivery)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb)`, place.worldID, place.mapKey, character, node.Key, generation, receipt.ID,
		receipt.Item.Key, receipt.Item.Quantity, receipt.Progress.Level, receipt.Progress.Experience, claimedAt, available, deliveryJSON)
	receipt.AvailableAt = collectionTime(available)
	if err != nil {
		return CollectionReceipt{}, err
	}
	event := objectives.Event{Kind: objectives.Collection, Map: place.mapKey, Source: node.Key,
		Key: receipt.ID, At: claimedAt.UTC(), Account: profile.AccountID}
	if err := s.objectives.RecordTx(ctx, tx, event); err != nil {
		return CollectionReceipt{}, err
	}
	if node.Kind == exploration.CollectionChest {
		event.Kind = objectives.Chest
		if err := s.objectives.RecordTx(ctx, tx, event); err != nil {
			return CollectionReceipt{}, err
		}
	}
	return receipt, nil
}
