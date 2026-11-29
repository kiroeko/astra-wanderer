package exploration

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	WorldObjectCollection = "world_objects"
	worldObjectStateKey   = "objects"
	maxWorldObjectBytes   = netcode.MaxWorldStateBytes / 2
)

// WorldObject is an authored mechanism that can be permanently activated
// through an authorized interaction in a personal expedition world.
type WorldObject struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	Position Point  `json:"position"`
	Radius   int32  `json:"radius"`
}

func (m Layout) WorldObject(key string) (WorldObject, bool) {
	if m.collision != nil {
		object, found := m.collision.worldObjects[key]
		return object, found
	}
	for _, object := range m.WorldObjects {
		if object.Key == key {
			return object, true
		}
	}
	return WorldObject{}, false
}

func (m Layout) CanActivate(object WorldObject, actor netcode.ActorState) bool {
	return combat.ReadView(actor).GetHealth() > 0 &&
		m.InterestGrid().InView(actor, 0, object.Position.X, object.Position.Z) &&
		WithinRadius(object.Position, actor, object.Radius)
}

func (o WorldObject) RegionChange(active bool) (netcode.RegionChange, error) {
	view := struct {
		WorldObject
		Active bool `json:"active"`
	}{o, active}
	data, err := json.Marshal(view)
	return netcode.RegionChange{Record: netcode.RoomRecord{Collection: WorldObjectCollection, ID: o.Key, Data: data},
		X: o.Position.X, Z: o.Position.Z}, err
}

func (c *CollisionCatalog) indexWorldObjects(objects []WorldObject) error {
	if len(objects) == 0 {
		return nil
	}
	c.worldObjects = make(map[string]WorldObject, len(objects))
	c.objectCells = make(map[netcode.ChunkID][]WorldObject)
	for _, object := range objects {
		if _, exists := c.worldObjects[object.Key]; exists || !validKey(object.Key) || !validLabel(object.Name) ||
			!c.Walkable(0, object.Position) || object.Radius < 1 || object.Radius > 3_000 {
			return fmt.Errorf("invalid or duplicate personal world object %q", object.Key)
		}
		c.worldObjects[object.Key] = object
		cell := c.grid.ChunkAt(0, object.Position.X, object.Position.Z)
		c.objectCells[cell] = append(c.objectCells[cell], object)
	}
	return nil
}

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
