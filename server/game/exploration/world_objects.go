package exploration

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math/bits"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	WorldObjectRecordsPerTick = 448
	WorldObjectBytesPerTick   = 32 << 10
)

// WorldObject is an authored personal world mechanism. A named reset group
// makes its activation reversible while preserving its first use.
type WorldObject struct {
	Key         string                `json:"key"`
	Name        string                `json:"name"`
	Position    Point                 `json:"position"`
	Height      int32                 `json:"height,omitempty"`
	Radius      int32                 `json:"radius"`
	OpensDoor   *Rect                 `json:"opens_door,omitempty"`
	OpensVolume *spatial.Box          `json:"opens_volume,omitempty"`
	QuestOnly   bool                  `json:"quest_only,omitempty"`
	PlayerXP    int64                 `json:"player_xp,omitempty"`
	Interaction ObjectInteraction     `json:"interaction,omitempty"`
	RewardTo    ObjectRewardRecipient `json:"reward_to,omitempty"`
	ResetGroup  string                `json:"reset_group,omitempty"`
}

type ObjectInteraction string

const (
	ObjectEditors ObjectInteraction = "editors"
	ObjectOwner   ObjectInteraction = "owner"
	ObjectMembers ObjectInteraction = "members"
)

type ObjectRewardRecipient string

const (
	ObjectRewardActor ObjectRewardRecipient = "actor"
	ObjectRewardOwner ObjectRewardRecipient = "owner"
)

func (o WorldObject) AllowsInteraction(owner, editor bool) bool {
	switch o.Interaction {
	case ObjectOwner:
		return owner
	case ObjectMembers:
		return true
	case "", ObjectEditors:
		return editor
	default:
		return false
	}
}

func (o WorldObject) SpatialPoint() spatial.Point {
	return spatial.Point{X: o.Position.X, Y: o.Height, Z: o.Position.Z}
}

func (o WorldObject) OpensPassage() bool { return o.OpensDoor != nil || o.OpensVolume != nil }

func (m Layout) WorldObject(key string) (WorldObject, bool) {
	if m.Spatial != nil && m.spatialObjects.objects != nil {
		object, found := m.spatialObjects.objects[key]
		return object, found
	}
	if m.collision != nil {
		return m.collision.WorldObject(key)
	}
	for _, object := range m.WorldObjects {
		if object.Key == key {
			return object, true
		}
	}
	return WorldObject{}, false
}

func (c *CollisionCatalog) WorldObject(key string) (WorldObject, bool) {
	object, found := c.worldObjects[key]
	return object, found
}

func (m Layout) CanActivate(object WorldObject, actor netcode.ActorState) bool {
	return m.CanInteractAt(actor, object.SpatialPoint(), object.Radius) &&
		(m.Spatial != nil || m.InterestGrid().InView(actor, 0, object.Position.X, object.Position.Z))
}

func (m Layout) PuzzleObjects(group string) []WorldObject {
	var objects []WorldObject
	for _, object := range m.WorldObjects {
		if object.ResetGroup == group {
			objects = append(objects, object)
		}
	}
	return objects
}

func (m Layout) puzzleResets() []string {
	var groups []string
	for _, object := range m.WorldObjects {
		if object.ResetGroup != "" {
			groups = append(groups, object.ResetGroup)
		}
	}
	slices.Sort(groups)
	return slices.Compact(groups)
}

func (o WorldObject) MechanismView(id string, active bool) *WorldObjectsGraphMechanism {
	return &WorldObjectsGraphMechanism{ID: id, Key: o.Key, Name: o.Name, X: int64(o.Position.X), Z: int64(o.Position.Z),
		Radius: int64(o.Radius), Active: active}
}

func validWorldObject(object WorldObject) bool {
	return validKey(object.Key) && validLabel(object.Name) && object.Radius >= 1 && object.Radius <= 3_000 &&
		object.PlayerXP >= 0 && object.PlayerXP <= MaxPlayerXPAward && (!object.QuestOnly || object.PlayerXP == 0) &&
		(object.ResetGroup == "" || validKey(object.ResetGroup) && !object.QuestOnly) &&
		(object.Interaction == "" || object.Interaction == ObjectEditors || object.Interaction == ObjectOwner || object.Interaction == ObjectMembers) &&
		(object.RewardTo == "" || object.RewardTo == ObjectRewardActor || object.RewardTo == ObjectRewardOwner)
}

func worldObjectRecordCost(object WorldObject, id string, space uint32) (netcode.RegionUpdateCost, error) {
	view := object.MechanismView(id, false) // false is the larger bool encoding
	graph, err := view.BindStateGraph(0)
	if err != nil {
		return netcode.RegionUpdateCost{}, fmt.Errorf("bind world object %q: %w", object.Key, err)
	}
	initial, err := graph.PrepareRegionUpdate(space, object.Position.X, object.Position.Z)
	if err != nil {
		return netcode.RegionUpdateCost{}, fmt.Errorf("prepare world object %q: %w", object.Key, err)
	}
	cost := netcode.MeasureRegionUpdate(initial.Changes)
	if cost.Records > WorldObjectRecordsPerTick || cost.Bytes > WorldObjectBytesPerTick {
		return netcode.RegionUpdateCost{}, fmt.Errorf("world object %q cannot fit in one publication tick", object.Key)
	}
	return cost, nil
}

func (c *CollisionCatalog) indexWorldObjects(objects []WorldObject) error {
	c.worldObjects = make(map[string]WorldObject, len(objects))
	c.worldObjectIDs = make(map[string]string, len(objects))
	c.objectCells = make(map[netcode.ChunkID][]WorldObject)
	ordered := slices.Clone(objects)
	slices.SortFunc(ordered, func(a, b WorldObject) int { return cmp.Compare(a.Key, b.Key) })
	budget := netcode.MeasureRegionUpdate(c.portals)
	for i, object := range ordered {
		if _, exists := c.worldObjects[object.Key]; exists || !validWorldObject(object) ||
			!c.Walkable(0, object.Position) || object.Height != 0 || object.OpensVolume != nil {
			return fmt.Errorf("invalid or duplicate personal world object %q", object.Key)
		}
		id := "m" + strconv.FormatInt(int64(i), 36)
		cost, err := worldObjectRecordCost(object, id, 0)
		if err != nil {
			return err
		}
		budget.Records += cost.Records
		budget.Bytes += cost.Bytes
		doorCost := netcode.MeasureRegionUpdate(c.openDoors[object.Key])
		if doorCost.Records > WorldObjectRecordsPerTick || doorCost.Bytes > WorldObjectBytesPerTick {
			return fmt.Errorf("door for %q cannot fit in one publication tick", object.Key)
		}
		budget.Records += doorCost.Records
		budget.Bytes += doorCost.Bytes
		c.worldObjects[object.Key] = object
		c.worldObjectIDs[object.Key] = id
		cell := c.grid.ChunkAt(0, object.Position.X, object.Position.Z)
		c.objectCells[cell] = append(c.objectCells[cell], object)
	}
	c.regionFootprint = budget
	return nil
}

// WorldObjectGraphID returns the compact ID for the compiled layout. The graph
// carries the original key separately for interactions and persistent state.
func (c *CollisionCatalog) WorldObjectGraphID(key string) string { return c.worldObjectIDs[key] }

func (c *CollisionCatalog) WorldObjectSpace(WorldObject) uint32 { return 0 }

func (c *CollisionCatalog) ForEachWorldObject(cell netcode.ChunkID, visit func(WorldObject)) {
	for _, object := range c.objectCells[cell] {
		visit(object)
	}
}

// ProjectMechanisms adds the active objects of this authored map to a room
// snapshot. The catalogue order is fixed by the room's release fingerprint.
func (m Layout) ProjectMechanisms(state []byte, active map[string]bool) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(state, &doc); err != nil || doc == nil {
		return nil, fmt.Errorf("invalid personal world document")
	}
	if len(active) == 0 {
		delete(doc, "mechanisms")
		return json.Marshal(doc)
	}
	bits := make([]byte, (len(m.WorldObjects)+7)/8)
	for idx, object := range m.WorldObjects {
		if active[object.Key] {
			bits[idx/8] |= 1 << (idx % 8)
		}
	}
	encoded, err := json.Marshal(bits)
	if err != nil {
		return nil, err
	}
	doc["mechanisms"] = encoded
	return json.Marshal(doc)
}

func (m Layout) OpenMechanisms(state []byte) (map[string]bool, error) {
	var doc struct {
		Mechanisms []byte `json:"mechanisms"`
	}
	if err := json.Unmarshal(state, &doc); err != nil {
		return nil, fmt.Errorf("decode room mechanisms: %w", err)
	}
	active := make(map[string]bool)
	if len(doc.Mechanisms) == 0 {
		return active, nil
	}
	if len(doc.Mechanisms) != (len(m.WorldObjects)+7)/8 ||
		len(m.WorldObjects)%8 != 0 && doc.Mechanisms[len(doc.Mechanisms)-1]>>(len(m.WorldObjects)%8) != 0 {
		return nil, fmt.Errorf("invalid mechanism bitmap for %q", m.Key)
	}
	for i, mask := range doc.Mechanisms {
		for mask != 0 {
			index := i*8 + bits.TrailingZeros8(mask)
			active[m.WorldObjects[index].Key] = true
			mask &= mask - 1
		}
	}
	return active, nil
}
