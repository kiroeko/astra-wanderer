// Package jsondoc provides shared bounded JSON Schema compilation and decoding.
package jsondoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// A definition can reference its own fragments and the bundled metaschemas.
type localSchemas struct{}

func (localSchemas) Load(url string) (any, error) {
	return nil, fmt.Errorf("external schema reference %q", url)
}

// Decode preserves exact JSON number literals and bounds their exponents.
func Decode(data []byte) (any, error) {
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return value, checkNumbers(value)
}

// Bound exponent work before the schema validator evaluates exact rationals.
func checkNumbers(value any) error {
	switch value := value.(type) {
	case json.Number:
		text := value.String()
		if marker := strings.IndexAny(text, "Ee"); marker != -1 {
			exponent, err := strconv.ParseInt(text[marker+1:], 10, 32)
			if err != nil || exponent < -324 || exponent > 308 {
				return fmt.Errorf("number exponent outside supported JSON range")
			}
		}
		if _, err := value.Float64(); err != nil {
			return fmt.Errorf("number outside supported JSON range")
		}
	case map[string]any:
		for key, member := range value {
			if err := checkNumbers(member); err != nil {
				return fmt.Errorf("field %q: %w", key, err)
			}
		}
	case []any:
		for index, member := range value {
			if err := checkNumbers(member); err != nil {
				return fmt.Errorf("array index %d: %w", index, err)
			}
		}
	}
	return nil
}

// Compile builds a schema with local references and bundled metaschemas.
func Compile(uri string, document any) (*jsonschema.Schema, error) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(localSchemas{})
	if err := compiler.AddResource(uri, document); err != nil {
		return nil, err
	}
	return compiler.Compile(uri)
}

// ValidObject bounds both the supplied JSON and its compact representation.
func ValidObject(data []byte, maximum int) bool {
	if len(data) > 4*maximum || !bytes.HasPrefix(bytes.TrimSpace(data), []byte{'{'}) {
		return false
	}
	var compact bytes.Buffer
	return json.Compact(&compact, data) == nil && compact.Len() <= maximum
}

// ValidDepth checks the nesting of an already validated JSON value.
func ValidDepth(encoded []byte, maximum int) bool {
	depth := 0
	inString := false
	for index := 0; index < len(encoded); index++ {
		if inString {
			switch encoded[index] {
			case '\\':
				index++
			case '"':
				inString = false
			}
			continue
		}
		switch encoded[index] {
		case '"':
			inString = true
		case '{', '[':
			depth++
			if depth > maximum {
				return false
			}
		case '}', ']':
			depth--
		}
	}
	return true
}
