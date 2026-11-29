package game

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

var errCollectionUnavailable = &backend.HTTPError{
	Status: http.StatusConflict, Code: "collection_unavailable",
	Message: "collection generation is unavailable",
}

var errCollectionLocked = &backend.HTTPError{
	Status: http.StatusConflict, Code: "collection_locked",
	Message: "a shared mechanism must unlock this collection",
}

type CollectionNodeView struct {
	Key         string            `json:"key"`
	Name        string            `json:"name"`
	Kind        string            `json:"kind"`
	Position    exploration.Point `json:"position"`
	Radius      int32             `json:"radius"`
	Generation  int64             `json:"generation"`
	Ready       bool              `json:"ready"`
	Locked      bool              `json:"locked"`
	AvailableAt *time.Time        `json:"available_at,omitempty"`
}

type CollectionReceipt struct {
	ID          string              `json:"id"`
	Node        string              `json:"node"`
	Generation  int64               `json:"generation"`
	Item        backend.ItemStack   `json:"item"`
	Experience  int64               `json:"experience"`
	Progress    ExplorationProgress `json:"progress"`
	AvailableAt *time.Time          `json:"available_at,omitempty"`
}

func (s *Service) nearbyCollections(ctx context.Context, place lootLocation, character string) ([]CollectionNodeView, error) {
	nodes := s.Layouts[place.mapKey].CollectionNodesInView(place.member.Actor)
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
	indices := make(map[string]int, len(nodes))
	for index, node := range nodes {
		keys = append(keys, node.Key)
		indices[node.Key] = index
		locked := node.RequiresMechanism != "" && !opened[node.RequiresMechanism]
		views[index] = CollectionNodeView{Key: node.Key, Name: node.Name, Kind: node.Kind, Position: node.Position,
			Radius: node.Radius, Generation: 1, Ready: !locked, Locked: locked}
	}
	rows, err := s.Store.DB().QueryContext(ctx, `SELECT keys.key, latest.generation, latest.available_at,
		COALESCE(latest.available_at <= statement_timestamp(), FALSE)
		FROM unnest($4::varchar[]) keys(key)
		JOIN LATERAL (SELECT generation, available_at FROM exploration_collection_receipts
			WHERE world_id = $1 AND map_key = $2 AND character_id = $3 AND node_key = keys.key
			ORDER BY generation DESC LIMIT 1) latest ON TRUE`, place.worldID, place.mapKey, character, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var generation int64
		var available sql.NullTime
		var ready bool
		if err := rows.Scan(&key, &generation, &available, &ready); err != nil {
			return nil, err
		}
		view := &views[indices[key]]
		view.Generation, view.Ready = generation, false
		if generation < math.MaxInt64 {
			view.Generation++
			view.Ready = view.Kind == exploration.CollectionGather && ready && !view.Locked
		}
		view.AvailableAt = collectionTime(available)
	}
	return views, rows.Err()
}

func collectionTime(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	instant := value.Time.UTC()
	return &instant
}

func (s *Service) claimCollection(ctx context.Context, room string, caller backend.Identity, character, key string, generation int64) (CollectionReceipt, error) {
	var receipt CollectionReceipt
	err := s.Rooms.WithMember(room, caller.ID, character, func(member backend.MemberRoom) error {
		place, grid, err := s.lootInteraction(member)
		if err != nil {
			return err
		}
		if place.worldID == "" {
			return backend.ErrNotFound
		}
		layout := s.Layouts[place.mapKey]
		node, found := layout.CollectionNode(key)
		if !found {
			return backend.ErrNotFound
		}
		catalog, err := layout.CollisionCatalog()
		if err != nil {
			return err
		}
		actor := member.Actor
		inRange := combat.ReadView(actor).GetHealth() > 0 && grid.InView(actor, 0, node.Position.X, node.Position.Z) &&
			exploration.WithinRadius(node.Position, actor, node.Radius)
		receipt, err = backend.InTx(ctx, s.Store, func(tx *sql.Tx) (CollectionReceipt, error) {
			if err := s.Rooms.FencePersonalAction(ctx, tx, member, caller, character); err != nil {
				return CollectionReceipt{}, err
			}
			var opened map[string]bool
			if catalog.HasPuzzleDoors() || node.RequiresMechanism != "" {
				var err error
				opened, err = readOpenMechanisms(ctx, tx, place.worldID, place.mapKey)
				if err != nil {
					return CollectionReceipt{}, err
				}
			}
			reachable := inRange && catalog.InteractionSegmentClear(exploration.Point{X: actor.X, Z: actor.Z}, node.Position, opened)
			return claimCollectionTx(ctx, tx, place, caller.ID, character, node, generation, reachable, opened)
		})
		return err
	})
	return receipt, err
}

func claimCollectionTx(ctx context.Context, tx *sql.Tx, place lootLocation, account, character string, node exploration.CollectionNode,
	generation int64, reachable bool, opened map[string]bool) (CollectionReceipt, error) {
	profile, err := backend.ScanCharacter(tx.QueryRowContext(ctx, `SELECT `+backend.CharacterColumns+` FROM characters
		WHERE id = $1 AND account_id = $2 FOR UPDATE`, character, account))
	if err != nil {
		return CollectionReceipt{}, err
	}
	const nodeReceipt = ` WHERE world_id = $1 AND map_key = $2 AND character_id = $3 AND node_key = $4`
	args := []any{place.worldID, place.mapKey, character, node.Key}
	receipt := CollectionReceipt{Node: node.Key, Generation: generation}
	var available sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT id, item_key, quantity, experience, level_after, experience_after, available_at
		FROM exploration_collection_receipts`+nodeReceipt+` AND generation = $5`, append(args, generation)...).
		Scan(&receipt.ID, &receipt.Item.Key, &receipt.Item.Quantity, &receipt.Experience, &receipt.Progress.Level, &receipt.Progress.Experience, &available)
	if !backend.IsMissing(err) {
		receipt.AvailableAt = collectionTime(available)
		return receipt, err
	}
	if node.RequiresMechanism != "" && !opened[node.RequiresMechanism] {
		return CollectionReceipt{}, errCollectionLocked
	}
	if !reachable {
		return CollectionReceipt{}, errInteractionOutOfRange
	}
	var prior int64
	ready := true
	err = tx.QueryRowContext(ctx, `SELECT generation, COALESCE(available_at <= statement_timestamp(), FALSE)
		FROM exploration_collection_receipts`+nodeReceipt+` ORDER BY generation DESC LIMIT 1`, args...).Scan(&prior, &ready)
	if err != nil && !backend.IsMissing(err) {
		return CollectionReceipt{}, err
	}
	if !ready || prior == math.MaxInt64 || generation != prior+1 || node.Kind == exploration.CollectionChest && prior != 0 {
		return CollectionReceipt{}, errCollectionUnavailable
	}
	progress, err := readProgress(profile)
	if err != nil {
		return CollectionReceipt{}, err
	}
	key := fmt.Sprintf("collection/%s/%s/%s/%s/%d", place.worldID, place.mapKey, character, node.Key, generation)
	digest := sha256.Sum256([]byte(key))
	receipt.ID = hex.EncodeToString(digest[:])
	receipt.Item = backend.ItemStack{Key: node.Reward.Item, Quantity: node.Reward.Quantity}
	receipt.Experience = node.Reward.Experience
	receipt.Progress, err = awardExplorationItem(ctx, tx, profile, "collection", Loot{
		ID: receipt.ID, Item: receipt.Item, Experience: receipt.Experience,
	}, progress)
	if err != nil {
		return CollectionReceipt{}, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO exploration_collection_receipts
		(world_id, map_key, character_id, node_key, generation, id, item_key, quantity, experience, level_after, experience_after, available_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,CASE WHEN $12::integer > 0 THEN statement_timestamp()+make_interval(secs => $12::integer) END)
		RETURNING available_at`, place.worldID, place.mapKey, character, node.Key, generation, receipt.ID, receipt.Item.Key,
		receipt.Item.Quantity, receipt.Experience, receipt.Progress.Level, receipt.Progress.Experience, node.RespawnSeconds).Scan(&available)
	receipt.AvailableAt = collectionTime(available)
	return receipt, err
}
