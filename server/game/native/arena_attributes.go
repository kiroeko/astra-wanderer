//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type arenaInitial struct {
	AttributeView []string `json:"attribute_view"`
}

// ArenaInitial uses the same configured selection for live rooms and replay.
func ArenaInitial(fields []string) ([]byte, error) {
	if fields == nil {
		fields = []string{"attack_damage", "attack_range", "move_units_per_tick"}
	}
	if _, err := arenaAttributePlanFor(fields); err != nil {
		return nil, err
	}
	fields = slices.Clone(fields)
	slices.Sort(fields)
	return json.Marshal(arenaInitial{AttributeView: fields})
}

type nativeAttributeName [32]byte

type nativeAttributeValue struct {
	kind   uint32
	value  int32
	length uint32
	text   [1024]byte
}

func (v *nativeAttributeValue) graphValue() (netcode.StateGraphValue, bool, error) {
	switch v.kind {
	case 0:
		return netcode.StateGraphValue{}, false, nil
	case 1:
		return netcode.StateGraphBool(v.value != 0), true, nil
	case 2:
		return netcode.StateGraphInt64(int64(v.value)), true, nil
	case 3:
		return netcode.StateGraphDecimal(v.value), true, nil
	case 4:
		if v.length <= uint32(len(v.text)) {
			return netcode.StateGraphString(string(v.text[:v.length])), true, nil
		}
	}
	return netcode.StateGraphValue{}, false, errors.New("invalid native attribute payload")
}

type arenaAttributePlan struct {
	keys  []string
	names []nativeAttributeName
}

func arenaAttributePlanFor(fields []string) (arenaAttributePlan, error) {
	if len(fields) > 64 {
		return arenaAttributePlan{}, errors.New("the native attribute view accepts up to 64 names")
	}
	plan := arenaAttributePlan{keys: fields, names: make([]nativeAttributeName, len(fields))}
	seen := make(map[string]bool, len(fields))
	for i, key := range fields {
		if !keys.Valid(key, len(nativeAttributeName{})) || key != strings.ToLower(key) || strings.Contains(key, ".") || seen[key] {
			return arenaAttributePlan{}, fmt.Errorf("invalid or duplicate attribute view name %q", key)
		}
		seen[key] = true
		copy(plan.names[i][:], key)
	}
	return plan, nil
}

type arenaAttributeSeat struct {
	owner   netcode.ActorID
	view    *CombatAttributesCharacter
	bound   *netcode.BoundStateGraph
	records []netcode.RoomRecord
}

type arenaAttributeProjection struct {
	plan  arenaAttributePlan
	batch []nativeAttributeValue
	seats [ArenaPlayerCapacity]arenaAttributeSeat
}

func (a *arena) appendAttributeRecords(dst []netcode.RoomRecord) ([]netcode.RoomRecord, error) {
	projection := &a.attributes
	if len(projection.plan.keys) == 0 {
		return dst, nil
	}
	if projection.batch == nil {
		projection.batch = make([]nativeAttributeValue, len(projection.plan.keys))
	}
	for seat, owner := range a.players {
		if owner == 0 {
			projection.seats[seat] = arenaAttributeSeat{}
			continue
		}
		view := &projection.seats[seat]
		if view.owner != owner {
			source := &CombatAttributesCharacter{ID: "p" + strconv.Itoa(seat),
				Stats: make(map[string]netcode.StateGraphValue)}
			bound, err := source.BindStateGraph(owner)
			if err != nil {
				return nil, err
			}
			*view = arenaAttributeSeat{owner: owner, view: source, bound: bound}
		}
		if a.lib.readCombatAttributes(a.handle, seat, projection.plan.names, projection.batch) != 0 {
			return nil, errors.New("cannot read the C++ character attribute view")
		}
		changed := view.records == nil
		for i, name := range projection.plan.keys {
			value, exists, err := projection.batch[i].graphValue()
			if err != nil {
				return nil, fmt.Errorf("project attribute %q: %w", name, err)
			}
			previous, was := view.view.Stats[name]
			if exists && (!was || previous != value) {
				view.view.Stats[name] = value
				changed = true
			} else if !exists && was {
				delete(view.view.Stats, name)
				changed = true
			}
		}
		if changed {
			records, err := view.bound.AppendRecords(nil)
			if err != nil {
				return nil, err
			}
			view.records = records
		}
		dst = append(dst, view.records...)
	}
	return dst, nil
}
