package netcode

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

type StateGraphValueKind string

const (
	StateGraphBoolKind    StateGraphValueKind = "bool"
	StateGraphInt64Kind   StateGraphValueKind = "int64"
	StateGraphDecimalKind StateGraphValueKind = "decimal"
	StateGraphStringKind  StateGraphValueKind = "string"
)

// StateGraphValue is a typed entry in a StateGraph values field. The zero value
// is invalid. Omit a map entry to represent absence.
type StateGraphValue struct {
	kind  StateGraphValueKind
	value int64
	text  string
}

func StateGraphBool(value bool) StateGraphValue {
	if value {
		return StateGraphValue{kind: StateGraphBoolKind, value: 1}
	}
	return StateGraphValue{kind: StateGraphBoolKind}
}

func StateGraphInt64(value int64) StateGraphValue {
	return StateGraphValue{kind: StateGraphInt64Kind, value: value}
}

// StateGraphDecimal represents a signed fixed-point value in thousandths.
func StateGraphDecimal(raw int32) StateGraphValue {
	return StateGraphValue{kind: StateGraphDecimalKind, value: int64(raw)}
}

func StateGraphString(value string) StateGraphValue {
	return StateGraphValue{kind: StateGraphStringKind, text: value}
}

func (v StateGraphValue) Kind() StateGraphValueKind { return v.kind }

func (v StateGraphValue) MarshalJSON() ([]byte, error) {
	var value any
	switch v.kind {
	case StateGraphBoolKind:
		value = v.value != 0
	case StateGraphInt64Kind, StateGraphDecimalKind:
		value = v.value
	case StateGraphStringKind:
		if len(v.text) > MaxRecordData || !utf8.ValidString(v.text) {
			return nil, fmt.Errorf("invalid state graph value text")
		}
		value = v.text
	default:
		return nil, fmt.Errorf("invalid state graph value kind %q", v.kind)
	}
	return json.Marshal([2]any{v.kind, value})
}
