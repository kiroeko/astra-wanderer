package exploration

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	worldObjectStateKey       = "objects"
	maxWorldObjectBytes       = netcode.MaxWorldStateBytes / 2
	WorldObjectRecordsPerTick = 448
	WorldObjectBytesPerTick   = 32 << 10
)

// WorldObject is an authored mechanism that can be permanently activated
// through an authorized interaction in a personal expedition world.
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

func (o WorldObject) MechanismView(id string, active bool) *WorldObjectsGraphMechanism {
	return &WorldObjectsGraphMechanism{ID: id, Key: o.Key, Name: o.Name, X: int64(o.Position.X), Z: int64(o.Position.Z),
		Radius: int64(o.Radius), Active: active}
}

func validWorldObject(object WorldObject) bool {
	return validKey(object.Key) && validLabel(object.Name) && object.Radius >= 1 && object.Radius <= 3_000 &&
		object.PlayerXP >= 0 && object.PlayerXP <= MaxPlayerXPAward && (!object.QuestOnly || object.PlayerXP == 0) &&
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

// Reserve part of the room-state budget for other world facts. Validate the
// document for every activated object in the family before admitting players.
func validateWorldObjectBudgets(layouts []Layout) error {
	families := make(map[string]map[string][]string)
	for _, m := range layouts {
		if len(m.WorldObjects) == 0 {
			continue
		}
		family := m.Key
		if m.Parent != "" {
			family = m.Parent
		}
		if families[family] == nil {
			families[family] = make(map[string][]string)
		}
		for _, object := range m.WorldObjects {
			families[family][m.Key] = append(families[family][m.Key], object.Key)
		}
	}
	for family, maps := range families {
		data, err := json.Marshal(maps)
		if err != nil {
			return err
		}
		if len(data) > maxWorldObjectBytes {
			return fmt.Errorf("exploration world %q exceeds the %d-byte object save budget", family, maxWorldObjectBytes)
		}
	}
	return nil
}

func ActiveWorldObjects(state []byte, mapKey string) ([]string, error) {
	var doc struct {
		Objects map[string][]string `json:"objects"`
	}
	if err := json.Unmarshal(state, &doc); err != nil {
		return nil, fmt.Errorf("decode personal world objects: %w", err)
	}
	return doc.Objects[mapKey], nil
}

// ActivateWorldObject preserves every other field in the v1 world document.
// changed is false when the irreversible effect was already committed.
func ActivateWorldObject(state json.RawMessage, mapKey, key string) (data json.RawMessage, changed bool, err error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(state, &doc); err != nil || doc == nil {
		return nil, false, fmt.Errorf("invalid personal world document")
	}
	objects := make(map[string][]string)
	if raw := doc[worldObjectStateKey]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &objects); err != nil || objects == nil {
			return nil, false, fmt.Errorf("invalid personal world object state")
		}
	}
	if slices.Contains(objects[mapKey], key) {
		return nil, false, nil
	}
	objects[mapKey] = append(objects[mapKey], key)
	slices.Sort(objects[mapKey])
	encoded, err := json.Marshal(objects)
	if err != nil {
		return nil, false, err
	}
	if len(encoded) > maxWorldObjectBytes {
		return nil, false, fmt.Errorf("personal world object save exceeds its budget")
	}
	doc[worldObjectStateKey] = encoded
	data, err = json.Marshal(doc)
	return data, err == nil, err
}
