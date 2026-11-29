package netcode

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// StateGraph is the shared type contract for a graph projected onto room records.
type StateGraph struct {
	collection  string
	fingerprint [sha256.Size]byte
	root        string
	types       map[string][]stateGraphField
}

type stateGraphField struct {
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Target   *string `json:"target"`
	Optional bool    `json:"optional,omitempty"`
}

// ParseStateGraph validates one v1 graph declaration. Both peers fingerprint the
// exact bytes of the declaration, including whitespace.
func ParseStateGraph(data []byte) (*StateGraph, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("state graph declaration requires UTF-8 JSON")
	}
	var spec struct {
		Version    int                          `json:"version"`
		Collection string                       `json:"collection"`
		Root       string                       `json:"root"`
		Types      map[string][]stateGraphField `json:"types"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&spec); err != nil {
		return nil, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("unexpected data after state graph")
	}
	if spec.Version != 1 || !validRecordName(spec.Collection, 32) || spec.Types[spec.Root] == nil ||
		len(spec.Types) > maxStateSchemaFields {
		return nil, errors.New("invalid state graph version, collection, root or type count")
	}
	for name, fields := range spec.Types {
		if !validGraphName(name) || fields == nil || len(fields) > maxStateSchemaFields {
			return nil, fmt.Errorf("invalid state graph type %q", name)
		}
		seen := make(map[string]bool, len(fields))
		for _, field := range fields {
			validType := false
			switch field.Type {
			case "ref", "map", "list":
				validType = field.Target != nil && spec.Types[*field.Target] != nil && !field.Optional
			case "values":
				validType = field.Target == nil && !field.Optional
			default:
				validType = scalarKinds[field.Type] != reflect.Invalid && field.Target == nil
			}
			if !validType || !validGraphName(field.Name) || seen[field.Name] {
				return nil, fmt.Errorf("invalid or duplicate state graph field %s.%s", name, field.Name)
			}
			seen[field.Name] = true
		}
	}
	return &StateGraph{collection: spec.Collection, fingerprint: sha256.Sum256(data), root: spec.Root, types: spec.Types}, nil
}

// Fingerprint identifies this exact declaration in the room release.
func (s *StateGraph) Fingerprint() [sha256.Size]byte { return s.fingerprint }

func validGraphName(name string) bool {
	return validRecordName(name, 32) && !strings.Contains(name, ".")
}

// BoundStateGraph reads a room-owned graph of ordinary Go structs at publication
// time. Every node and edge belongs to the root's visibility scope.
type BoundStateGraph struct {
	schema *StateGraph
	source reflect.Value
	root   *graphNodeBinding
	rootID string
	owner  ActorID

	last     map[string]graphValue
	regional []RoomRecord
	space    uint32
	x, z     int32
}

type graphNodeBinding struct {
	name    string
	idIndex int
	fields  []graphFieldBinding
}

type graphFieldBinding struct {
	stateGraphField
	index  int
	target *graphNodeBinding
}

type graphSourceType struct {
	node   string
	source reflect.Type
}

// Bind checks the root and each reachable declaration against the source Go
// types. Node ID and members use exported fields and honor json field names.
func (s *StateGraph) Bind(owner ActorID, source any) (*BoundStateGraph, error) {
	if s == nil || s.types == nil {
		return nil, errors.New("invalid state graph declaration")
	}
	value := reflect.ValueOf(source)
	if value.Kind() != reflect.Pointer || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return nil, errors.New("state graph binding requires a non-nil pointer to a struct")
	}
	root, err := s.bindNode(s.root, value.Type(), make(map[graphSourceType]*graphNodeBinding))
	if err != nil {
		return nil, err
	}
	id := value.Elem().Field(root.idIndex).String()
	if !validGraphName(id) || len(id)*2+1 > 48 {
		return nil, fmt.Errorf("invalid or oversized state graph root ID %q", id)
	}
	return &BoundStateGraph{schema: s, owner: owner, source: value, root: root, rootID: id}, nil
}

func (s *StateGraph) bindNode(name string, pointer reflect.Type, seen map[graphSourceType]*graphNodeBinding) (*graphNodeBinding, error) {
	key := graphSourceType{node: name, source: pointer}
	if bound := seen[key]; bound != nil {
		return bound, nil
	}
	if pointer.Kind() != reflect.Pointer || pointer.Elem().Kind() != reflect.Struct {
		return nil, fmt.Errorf("state graph type %q requires a pointer to a struct", name)
	}
	value := pointer.Elem()
	members := make(map[string]int)
	for index := range value.NumField() {
		member := value.Field(index)
		tag, _, _ := strings.Cut(member.Tag.Get("json"), ",")
		if !member.IsExported() || tag == "-" {
			continue
		}
		if tag == "" {
			tag = strings.ToLower(member.Name)
		}
		if _, duplicate := members[tag]; duplicate {
			return nil, fmt.Errorf("duplicate state graph member mapping %s.%s", name, tag)
		}
		members[tag] = index
	}
	id, exists := members["id"]
	if !exists || value.Field(id).Type.Kind() != reflect.String {
		return nil, fmt.Errorf("state graph type %q requires an exported string ID", name)
	}

	bound := &graphNodeBinding{name: name, idIndex: id}
	seen[key] = bound
	for _, field := range s.types[name] {
		index, exists := members[field.Name]
		if !exists {
			return nil, fmt.Errorf("unbound state graph field %s.%s", name, field.Name)
		}
		member := value.Field(index).Type
		entry := graphFieldBinding{stateGraphField: field, index: index}
		switch field.Type {
		case "map", "values":
			if member.Kind() != reflect.Map || member.Key().Kind() != reflect.String {
				return nil, fmt.Errorf("state graph field %s.%s requires a string-keyed map", name, field.Name)
			}
			member = member.Elem()
		case "list":
			if member.Kind() != reflect.Slice {
				return nil, fmt.Errorf("state graph field %s.%s requires a slice", name, field.Name)
			}
			member = member.Elem()
		}
		if field.Target != nil {
			target, err := s.bindNode(*field.Target, member, seen)
			if err != nil {
				return nil, fmt.Errorf("state graph field %s.%s: %w", name, field.Name, err)
			}
			entry.target = target
		} else if field.Type == "values" {
			if member != reflect.TypeFor[StateGraphValue]() {
				return nil, fmt.Errorf("state graph field %s.%s requires StateGraphValue entries", name, field.Name)
			}
		} else {
			if member.Kind() == reflect.Pointer {
				member = member.Elem()
			}
			if member.Kind() != scalarKinds[field.Type] {
				return nil, fmt.Errorf("state graph field %s.%s requires %s", name, field.Name, field.Type)
			}
		}
		bound.fields = append(bound.fields, entry)
	}
	return bound, nil
}

type graphValue struct {
	scalar any
	record RoomRecord
}

type graphVisit struct {
	source reflect.Value
	name   string
}

type graphCapture struct {
	binding *BoundStateGraph
	nodes   map[string]graphVisit
	values  map[string]graphValue
}

func (b *BoundStateGraph) capture() ([]RoomRecord, map[string]graphValue, error) {
	if b.source.Elem().Field(b.root.idIndex).String() != b.rootID {
		return nil, nil, errors.New("state graph root ID changed after binding")
	}
	capture := graphCapture{
		binding: b,
		nodes:   make(map[string]graphVisit),
		values:  make(map[string]graphValue, len(b.last)),
	}
	if _, err := capture.visit(b.root, b.source); err != nil {
		return nil, nil, err
	}
	records := make([]RoomRecord, 0, len(capture.values))
	for _, value := range capture.values {
		records = append(records, value.record)
	}
	slices.SortFunc(records, compareRecordKey)
	return records, capture.values, nil
}

func (c *graphCapture) visit(binding *graphNodeBinding, source reflect.Value) (string, error) {
	if source.IsNil() {
		return "", fmt.Errorf("nil state graph collection element of type %q", binding.name)
	}
	node := source.Elem()
	id := node.Field(binding.idIndex).String()
	if !validGraphName(id) {
		return "", fmt.Errorf("invalid state graph node ID %q", id)
	}
	if prior, seen := c.nodes[id]; seen {
		if prior.name != binding.name || prior.source.Pointer() != source.Pointer() {
			return "", fmt.Errorf("distinct state graph nodes use ID %q", id)
		}
		return id, nil
	}
	c.nodes[id] = graphVisit{source, binding.name}
	prefix := c.binding.rootID + "." + id
	if err := c.emit(prefix, binding.name); err != nil {
		return "", err
	}
	for _, field := range binding.fields {
		member := node.Field(field.index)
		fieldID := prefix + "." + field.Name
		if err := c.field(field, fieldID, member); err != nil {
			return "", err
		}
	}
	return id, nil
}

func (c *graphCapture) field(field graphFieldBinding, id string, member reflect.Value) error {
	switch field.Type {
	case "ref":
		if member.IsNil() {
			return nil
		}
		return c.edge(id, field.target, member)
	case "map":
		entries := member.MapRange()
		for entries.Next() {
			key := entries.Key().String()
			if !validGraphName(key) {
				return fmt.Errorf("invalid state graph map key %q for %s", key, id)
			}
			if err := c.edge(id+"."+key, field.target, entries.Value()); err != nil {
				return err
			}
		}
	case "values":
		entries := member.MapRange()
		for entries.Next() {
			key := entries.Key().String()
			if !validGraphName(key) {
				return fmt.Errorf("invalid state graph value key %q for %s", key, id)
			}
			if err := c.emit(id+"."+key, entries.Value().Interface().(StateGraphValue)); err != nil {
				return err
			}
		}
	case "list":
		for index := range member.Len() {
			if err := c.edge(id+"."+strconv.Itoa(index), field.target, member.Index(index)); err != nil {
				return err
			}
		}
	default:
		if member.Kind() == reflect.Pointer {
			if member.IsNil() {
				return nil
			}
			member = member.Elem()
		}
		switch member.Kind() {
		case reflect.Bool:
			return c.emit(id, member.Bool())
		case reflect.Int64:
			return c.emit(id, member.Int())
		case reflect.Float64:
			return c.emit(id, member.Float())
		case reflect.String:
			return c.emit(id, member.String())
		}
	}
	return nil
}

func (c *graphCapture) edge(id string, binding *graphNodeBinding, target reflect.Value) error {
	node, err := c.visit(binding, target)
	if err != nil {
		return err
	}
	return c.emit(id, node)
}

func (c *graphCapture) emit(id string, scalar any) error {
	if len(id) > 48 || len(c.values) == MaxRegionChangesPerTick {
		return fmt.Errorf("state graph record ID or count exceeds capacity at %s", id)
	}
	if old, found := c.binding.last[id]; found && old.scalar == scalar {
		c.values[id] = old
		return nil
	}
	if value, text := scalar.(string); text && (len(value) > MaxRecordData || !utf8.ValidString(value)) {
		return fmt.Errorf("invalid text in state graph record %s", id)
	}
	payload, err := json.Marshal(scalar)
	if err != nil || len(payload) > MaxRecordData {
		return fmt.Errorf("invalid scalar in state graph record %s", id)
	}
	c.values[id] = graphValue{scalar, RoomRecord{Collection: c.binding.schema.collection, ID: id, Owner: c.binding.owner, Data: payload}}
	return nil
}

// AppendRecords appends the complete graph for a global room scope. The room
// sends a reliable baseline or an atomic patch of changed records to each seat.
func (b *BoundStateGraph) AppendRecords(dst []RoomRecord) ([]RoomRecord, error) {
	records, last, err := b.capture()
	if err != nil {
		return dst, err
	}
	b.last = last
	return append(dst, records...), nil
}

// AppendRegionChanges emits only changes to this graph's placed projection.
// Call once after all changes to the graph and its placement in the same tick.
func (b *BoundStateGraph) AppendRegionChanges(dst []RegionChange, space uint32, x, z int32) ([]RegionChange, error) {
	update, err := b.PrepareRegionUpdate(space, x, z)
	if err != nil {
		return dst, err
	}
	if len(dst)+len(update.Changes) > MaxRegionChangesPerTick {
		return dst, errors.New("state graph changes exceed regional record capacity")
	}
	update.Commit()
	return append(dst, update.Changes...), nil
}

// PrepareRegionUpdate builds a complete root transition. Commit it only after
// reserving space for every change in the transition.
func (b *BoundStateGraph) PrepareRegionUpdate(space uint32, x, z int32) (RegionUpdate, error) {
	current, last, err := b.capture()
	if err != nil {
		return RegionUpdate{}, err
	}
	var changes []RegionChange
	previous, remaining := b.regional, current
	moved := b.space != space || b.x != x || b.z != z
	for len(previous) > 0 || len(remaining) > 0 {
		switch {
		case len(remaining) == 0 || len(previous) > 0 && compareRecordKey(previous[0], remaining[0]) < 0:
			changes = append(changes, graphRemoval(previous[0]))
			previous = previous[1:]
		default:
			next := remaining[0]
			same := false
			if len(previous) > 0 && previous[0].ID == next.ID {
				same = bytes.Equal(previous[0].Data, next.Data)
				previous = previous[1:]
			}
			if moved || !same {
				changes = append(changes, RegionChange{Record: next, Space: space, X: x, Z: z})
			}
			remaining = remaining[1:]
		}
	}
	return RegionUpdate{Changes: changes, Commit: func() {
		b.last, b.regional = last, current
		b.space, b.x, b.z = space, x, z
	}}, nil
}

// RemoveRegionRecords unpublishes all records of the placed graph.
func (b *BoundStateGraph) RemoveRegionRecords(dst []RegionChange) []RegionChange {
	update := b.PrepareRegionRemoval()
	update.Commit()
	return append(dst, update.Changes...)
}

// AppendRegionSeed copies the root's committed regional view. Values staged
// for a later tick do not change the seed.
func (b *BoundStateGraph) AppendRegionSeed(dst []RegionChange) []RegionChange {
	for _, record := range b.regional {
		dst = append(dst, RegionChange{Record: record, Space: b.space, X: b.x, Z: b.z})
	}
	return dst
}

// PrepareRegionRemoval stages an entire root departure.
func (b *BoundStateGraph) PrepareRegionRemoval() RegionUpdate {
	changes := make([]RegionChange, 0, len(b.regional))
	for _, record := range b.regional {
		changes = append(changes, graphRemoval(record))
	}
	return RegionUpdate{Changes: changes, Commit: func() { b.regional = nil }}
}

func graphRemoval(record RoomRecord) RegionChange {
	return RegionChange{Record: RoomRecord{Collection: record.Collection, ID: record.ID}, Remove: true}
}
