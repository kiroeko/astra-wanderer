package exploration

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	CollectionChest  = "chest"
	CollectionGather = "gather"
	maxNodesPerCell  = 16
	MaxPlayerXPAward = 1_000_000_000
)

// CollectionNode is the immutable definition of a shared map object and its reward.
type CollectionNode struct {
	Key               string `json:"key"`
	Name              string `json:"name"`
	Kind              string `json:"kind"`
	Position          Point  `json:"position"`
	Radius            int32  `json:"radius"`
	RespawnSeconds    uint32 `json:"respawn_seconds,omitempty"`
	RequiresMechanism string `json:"requires_mechanism,omitempty"`
	Reward            Drop   `json:"reward"`
	PlayerXP          int64  `json:"player_xp,omitempty"`
}

func (c *CollisionCatalog) indexCollectionNodes(nodes []CollectionNode) error {
	if len(nodes) == 0 {
		return nil
	}
	c.collectionNodes = make(map[string]CollectionNode, len(nodes))
	c.collectionCells = make(map[netcode.ChunkID][]CollectionNode)
	for _, node := range nodes {
		_, duplicate := c.collectionNodes[node.Key]
		validKind := node.Kind == CollectionChest && node.RespawnSeconds == 0 ||
			node.Kind == CollectionGather && node.RespawnSeconds > 0 && node.RespawnSeconds <= 86_400
		if duplicate || !validKey(node.Key) || !validLabel(node.Name) || !validKind ||
			node.Radius < 1 || node.Radius > 3_000 || !c.Walkable(0, node.Position) ||
			!validKey(node.Reward.Item) || node.Reward.Quantity < 1 || node.Reward.Quantity > 10_000 ||
			node.Reward.Experience < 0 || node.Reward.Experience > 10_000 ||
			node.PlayerXP < 0 || node.PlayerXP > MaxPlayerXPAward {
			return fmt.Errorf("invalid collection node %q", node.Key)
		}
		if node.RequiresMechanism != "" {
			if _, known := c.WorldObject(node.RequiresMechanism); !known {
				return fmt.Errorf("collection node %q requires an unknown mechanism %q", node.Key, node.RequiresMechanism)
			}
		}
		cell := c.grid.ChunkAt(0, node.Position.X, node.Position.Z)
		if len(c.collectionCells[cell]) >= maxNodesPerCell {
			return fmt.Errorf("collection cell (%d, %d) exceeds %d nodes", cell.X, cell.Z, maxNodesPerCell)
		}
		c.collectionNodes[node.Key] = node
		c.collectionCells[cell] = append(c.collectionCells[cell], node)
	}
	return nil
}

func (m Layout) CollectionNode(key string) (CollectionNode, bool) {
	catalog, err := m.CollisionCatalog()
	if err != nil {
		return CollectionNode{}, false
	}
	node, found := catalog.collectionNodes[key]
	return node, found
}

func (m Layout) CollectionNodesInView(actor netcode.ActorState) []CollectionNode {
	catalog, err := m.CollisionCatalog()
	if err != nil || actor.Space != 0 || len(catalog.collectionCells) == 0 {
		return nil
	}
	var nodes []CollectionNode
	center := catalog.grid.ChunkAt(0, actor.X, actor.Z)
	catalog.grid.VisitNeighborhood(center, func(cell netcode.ChunkID) {
		nodes = append(nodes, catalog.collectionCells[cell]...)
	})
	slices.SortFunc(nodes, func(a, b CollectionNode) int { return cmp.Compare(a.Key, b.Key) })
	return nodes
}
