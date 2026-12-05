package exploration

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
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
	Key                      string `json:"key"`
	Name                     string `json:"name"`
	Kind                     string `json:"kind"`
	Position                 Point  `json:"position"`
	Height                   int32  `json:"height,omitempty"`
	Radius                   int32  `json:"radius"`
	RespawnSeconds           uint32 `json:"respawn_seconds,omitempty"`
	RequiresMechanism        string `json:"requires_mechanism,omitempty"`
	RequiresGuard            string `json:"requires_guard,omitempty"`
	RequiresExplorationSkill string `json:"requires_exploration_skill,omitempty"`
	Reward                   Drop   `json:"reward"`
	PlayerXP                 int64  `json:"player_xp,omitempty"`
}

type collectionIndex struct {
	nodes map[string]CollectionNode
	cells map[netcode.ChunkID][]CollectionNode
}

func buildCollectionIndex(nodes []CollectionNode, grid netcode.RecordGrid, locate func(CollectionNode) (uint32, bool),
	hasMechanism func(string) bool) (collectionIndex, error) {
	if len(nodes) == 0 {
		return collectionIndex{}, nil
	}
	index := collectionIndex{nodes: make(map[string]CollectionNode, len(nodes)), cells: make(map[netcode.ChunkID][]CollectionNode)}
	for _, node := range nodes {
		_, duplicate := index.nodes[node.Key]
		validKind := node.Kind == CollectionChest && node.RespawnSeconds == 0 ||
			node.Kind == CollectionGather && node.RespawnSeconds > 0 && node.RespawnSeconds <= 86_400
		space, validPosition := locate(node)
		if duplicate || !validKey(node.Key) || !validLabel(node.Name) || !validKind ||
			node.Radius < 1 || node.Radius > 3_000 || !validPosition ||
			!validGuardDrop(&node.Reward) || node.Kind == CollectionGather && node.Reward.Quantity != 1 ||
			node.PlayerXP < 0 || node.PlayerXP > MaxPlayerXPAward {
			return collectionIndex{}, fmt.Errorf("invalid collection node %q", node.Key)
		}
		if node.RequiresMechanism != "" && (hasMechanism == nil || !hasMechanism(node.RequiresMechanism)) {
			return collectionIndex{}, fmt.Errorf("collection node %q requires an unknown mechanism %q", node.Key, node.RequiresMechanism)
		}
		if node.RequiresExplorationSkill != "" && !keys.Valid(node.RequiresExplorationSkill, 64) {
			return collectionIndex{}, fmt.Errorf("collection node %q has an invalid exploration skill key", node.Key)
		}
		cell := grid.ChunkAt(space, node.Position.X, node.Position.Z)
		if len(index.cells[cell]) >= maxNodesPerCell {
			return collectionIndex{}, fmt.Errorf("collection cell (%d, %d) exceeds %d nodes", cell.X, cell.Z, maxNodesPerCell)
		}
		index.nodes[node.Key] = node
		index.cells[cell] = append(index.cells[cell], node)
	}
	return index, nil
}

func (c *CollisionCatalog) indexCollectionNodes(nodes []CollectionNode) error {
	index, err := buildCollectionIndex(nodes, c.grid, func(node CollectionNode) (uint32, bool) {
		return 0, node.Height == 0 && c.Walkable(0, node.Position)
	}, func(key string) bool {
		_, found := c.WorldObject(key)
		return found
	})
	c.collections = index
	return err
}

func (node CollectionNode) SpatialPoint() spatial.Point {
	return spatial.Point{X: node.Position.X, Y: node.Height, Z: node.Position.Z}
}

func (m Layout) collectionIndex() collectionIndex {
	if m.Spatial != nil {
		return m.spatialCollections
	}
	catalog, err := m.CollisionCatalog()
	if err != nil {
		return collectionIndex{}
	}
	return catalog.collections
}

func (m Layout) CollectionNode(key string) (CollectionNode, bool) {
	node, found := m.collectionIndex().nodes[key]
	return node, found
}

func (m Layout) CollectionNodesInView(actor netcode.ActorState) []CollectionNode {
	index := m.collectionIndex()
	if len(index.cells) == 0 {
		return nil
	}
	grid := m.InterestGrid()
	var nodes []CollectionNode
	center := grid.ChunkAt(actor.Space, actor.X, actor.Z)
	grid.VisitNeighborhood(center, func(cell netcode.ChunkID) {
		for _, node := range index.cells[cell] {
			if m.Spatial == nil || m.Spatial.Network.Includes(spatial.Point{X: actor.X, Y: actor.Y, Z: actor.Z}, node.SpatialPoint()) {
				nodes = append(nodes, node)
			}
		}
	})
	slices.SortFunc(nodes, func(a, b CollectionNode) int { return cmp.Compare(a.Key, b.Key) })
	return nodes
}
