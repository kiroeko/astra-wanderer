package game

import (
	"context"
	"database/sql"
	"math"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func (s *Service) nearbyCollections(ctx context.Context, place lootLocation, profile characters.Profile) ([]exploration.CollectionNodeView, error) {
	nodes := s.layouts[place.mapKey].CollectionNodesInView(place.member.Actor)
	views := make([]exploration.CollectionNodeView, len(nodes))
	if len(nodes) == 0 {
		return views, nil
	}
	var opened map[string]bool
	if slices.ContainsFunc(nodes, func(node exploration.CollectionNode) bool { return node.RequiresMechanism != "" }) {
		var err error
		opened, err = exploration.ReadOpenMechanisms(ctx, s.Store.DB(), place.worldID, place.mapKey)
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
		views[index] = exploration.CollectionNodeView{Key: node.Key, Name: node.Name, Kind: node.Kind, Position: node.Position, Height: node.Height,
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
		view.AvailableAt = exploration.CollectionTime(available)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if found == 0 {
		return nil, postgres.ErrNotFound
	}
	return slices.DeleteFunc(views, func(view exploration.CollectionNodeView) bool { return view.Key == "" }), nil
}

func (s *Service) canUseExplorationSkill(place lootLocation, skill string) bool {
	if skill == "" {
		return true
	}
	actor := place.member.Actor
	view := combat.ReadView(actor)
	template, found := s.templates.Lookup(view.GetCharacterTemplate())
	return found && s.layouts[place.mapKey].ActorCanInteract(actor) && template.ExplorationSkill.Key == skill
}

func (s *Service) claimCollection(ctx context.Context, room string, caller identity.Identity, character, key string, generation int64) (exploration.CollectionReceipt, error) {
	var receipt exploration.CollectionReceipt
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
		receipt, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (exploration.CollectionReceipt, error) {
			profile, err := member.LockCharacter(ctx, tx)
			if err != nil {
				return exploration.CollectionReceipt{}, err
			}
			var opened map[string]bool
			if node.RequiresMechanism != "" || catalog != nil && catalog.HasPuzzleDoors() || layout.HasSpatialDoors() {
				opened, err = exploration.ReadOpenMechanisms(ctx, tx, place.worldID, place.mapKey)
				if err != nil {
					return exploration.CollectionReceipt{}, err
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
	generation int64, reachable bool, opened map[string]bool) (exploration.CollectionReceipt, error) {
	receipt, claimedAt, err := exploration.ClaimCollectionTx(ctx, tx, place.dropScope(), profile, node, generation, reachable, opened,
		func() bool { return s.canUseExplorationSkill(place, node.RequiresExplorationSkill) },
		func() (exploration.ExplorationProgress, error) { return readProgress(profile) },
		func(receipt exploration.CollectionReceipt) (*assets.Delivery, error) {
			return s.deliverCollectionRewardTx(ctx, tx, profile, node, receipt)
		})
	if err != nil || claimedAt.IsZero() {
		return receipt, err
	}
	event := objectives.Event{Kind: objectives.Collection, Map: place.mapKey, Source: node.Key,
		Key: receipt.ID, At: claimedAt.UTC(), Account: profile.AccountID}
	if err := s.objectives.RecordTx(ctx, tx, event); err != nil {
		return exploration.CollectionReceipt{}, err
	}
	if node.Kind == exploration.CollectionChest {
		event.Kind = objectives.Chest
		if err := s.objectives.RecordTx(ctx, tx, event); err != nil {
			return exploration.CollectionReceipt{}, err
		}
	}
	return receipt, nil
}

func (s *Service) deliverCollectionRewardTx(ctx context.Context, tx *sql.Tx, profile characters.Profile, node exploration.CollectionNode, receipt exploration.CollectionReceipt) (*assets.Delivery, error) {
	if node.Kind == exploration.CollectionChest {
		writer, err := assets.LockCharacterTx(ctx, tx, profile.ID)
		if err != nil {
			return nil, err
		}
		credits, err := s.applyPlayerExperience(ctx, tx, profile.AccountID, node.PlayerXP, 0)
		if err != nil {
			return nil, err
		}
		delivery, err := writer.Deliver(ctx, assets.GoldCurrency, "collection", receipt.ID,
			assets.RewardBundle{Items: []assets.ItemStack{receipt.Item}, Currencies: credits})
		if err != nil {
			return nil, err
		}
		return &delivery, nil
	} else {
		if err := awardExplorationItem(ctx, tx, profile.ID, "collection", receipt.ID, receipt.Item); err != nil {
			return nil, err
		}
		if err := s.awardPlayerExperience(ctx, tx, profile.AccountID, "collection/"+receipt.ID, node.PlayerXP); err != nil {
			return nil, err
		}
	}
	return nil, nil
}
