package netcode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/wire"
	"google.golang.org/protobuf/proto"
)

const (
	maxStateContractsBytes = 8 << 10
	maxStateSchemaFields   = 128
)

// StateSchema describes independent fields in a room record collection.
type StateSchema struct {
	collection string
	fields     []schemaField
}

func stateContracts(schemas []*StateSchema) (*wire.StateContracts, error) {
	contracts := &wire.StateContracts{}
	seen := make(map[string]bool)
	for _, schema := range schemas {
		if schema == nil || schema.collection == "" || len(schema.fields) == 0 || seen[schema.collection] {
			return nil, errors.New("invalid or duplicate room state schema")
		}
		seen[schema.collection] = true
		contract := &wire.CollectionContract{Collection: schema.collection, Fields: make(map[string]string, len(schema.fields))}
		for _, field := range schema.fields {
			contract.Fields[field.Name] = field.Type
		}
		contracts.Collections = append(contracts.Collections, contract)
		if proto.Size(contracts) > maxStateContractsBytes {
			return nil, errors.New("room state contracts exceed 8 KiB")
		}
	}
	return contracts, nil
}

type schemaField struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Interpolate bool   `json:"interpolate,omitempty"`
}

var scalarKinds = map[string]reflect.Kind{
	"bool": reflect.Bool, "int64": reflect.Int64, "float64": reflect.Float64, "string": reflect.String,
}

func ParseStateSchema(data []byte) (*StateSchema, error) {
	var spec struct {
		Version    int           `json:"version"`
		Collection string        `json:"collection"`
		Fields     []schemaField `json:"fields"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&spec); err != nil {
		return nil, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("unexpected data after state schema")
	}
	if spec.Version != 1 || !validRecordName(spec.Collection, 32) || len(spec.Fields) == 0 || len(spec.Fields) > maxStateSchemaFields {
		return nil, errors.New("invalid state schema version, collection or field count")
	}
	names := make(map[string]bool)
	for _, field := range spec.Fields {
		if !validRecordName(field.Name, 32) || strings.Contains(field.Name, ".") || names[field.Name] ||
			scalarKinds[field.Type] == reflect.Invalid || field.Interpolate && field.Type != "float64" {
			return nil, fmt.Errorf("invalid or duplicate schema field %q", field.Name)
		}
		names[field.Name] = true
	}
	return &StateSchema{collection: spec.Collection, fields: spec.Fields}, nil
}

// BoundState reads exported fields from a live struct during World.Step.
// A scalar pointer can be nil to omit a single field from the visible state.
type BoundState struct {
	source reflect.Value
	fields []boundSchemaField
}

type boundSchemaField struct {
	index  int
	record RoomRecord
	last   any
}

// Bind maps fields by their JSON name or case-insensitive exported field name.
func (s *StateSchema) Bind(id string, owner ActorID, source any) (*BoundState, error) {
	value := reflect.ValueOf(source)
	if !validRecordName(id, 48) || value.Kind() != reflect.Pointer || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return nil, errors.New("schema binding requires a record id and pointer to a struct")
	}
	value = value.Elem()
	members := make(map[string]int)
	for i := 0; i < value.NumField(); i++ {
		member := value.Type().Field(i)
		tag, _, _ := strings.Cut(member.Tag.Get("json"), ",")
		if !member.IsExported() || tag == "-" {
			continue
		}
		name := tag
		if name == "" {
			name = strings.ToLower(member.Name)
		}
		if _, exists := members[name]; exists {
			return nil, fmt.Errorf("duplicate struct field mapping %q", name)
		}
		members[name] = i
	}
	bound := &BoundState{source: value}
	for _, field := range s.fields {
		index, ok := members[field.Name]
		key := id + "." + field.Name
		if !ok || len(key) > 48 {
			return nil, fmt.Errorf("unbound field or oversized record id %q", key)
		}
		memberType := value.Type().Field(index).Type
		if memberType.Kind() == reflect.Pointer {
			memberType = memberType.Elem()
		}
		if memberType.Kind() != scalarKinds[field.Type] {
			return nil, fmt.Errorf("schema field %q requires %s", field.Name, field.Type)
		}
		bound.fields = append(bound.fields, boundSchemaField{index: index, record: RoomRecord{Collection: s.collection, ID: key, Owner: owner}})
	}
	return bound, nil
}

// AppendRecords publishes the current fields. The normal room diff sends only
// changed values and removals. Unchanged scalar encodings are reused.
func (b *BoundState) AppendRecords(dst []RoomRecord) ([]RoomRecord, error) {
	start := len(dst)
	for i := range b.fields {
		field := &b.fields[i]
		member := b.source.Field(field.index)
		if member.Kind() == reflect.Pointer {
			if member.IsNil() {
				continue
			}
			member = member.Elem()
		}
		var value any
		switch member.Kind() {
		case reflect.Bool:
			value = member.Bool()
		case reflect.Int64:
			value = member.Int()
		case reflect.Float64:
			value = member.Float()
		case reflect.String:
			if len(member.String()) > MaxRecordData || !utf8.ValidString(member.String()) {
				return dst[:start], fmt.Errorf("invalid text in schema field %q", field.record.ID)
			}
			value = member.String()
		}
		if value != field.last {
			payload, err := json.Marshal(value)
			if err != nil || len(payload) > MaxRecordData {
				return dst[:start], fmt.Errorf("invalid scalar for schema field %q", field.record.ID)
			}
			field.last, field.record.Data = value, payload
		}
		dst = append(dst, field.record)
	}
	return dst, nil
}
