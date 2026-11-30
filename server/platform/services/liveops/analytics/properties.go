package analytics

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/jsondoc"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const MaxPropertyBytes = 4096

// NormalizeProperties validates the object supplied to the analytics store.
// Omitted properties are represented as an empty object.
func NormalizeProperties(input json.RawMessage) (json.RawMessage, error) {
	if len(input) == 0 {
		return json.RawMessage(`{}`), nil
	}
	properties := bytes.TrimSpace(input)
	if len(input) > MaxPropertyBytes || len(properties) == 0 || properties[0] != '{' ||
		!utf8.Valid(properties) || !json.Valid(properties) || !jsondoc.ValidDepth(properties, 16) {
		return nil, postgres.ErrInvalid
	}
	return properties, nil
}
