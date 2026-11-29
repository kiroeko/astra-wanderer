package configs

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestConfigContractSchemaValidation(t *testing.T) {
	spec := Definition{Key: "example", Schema: json.RawMessage(`{
		"$defs":{"setting":{"type":"number","minimum":1}},
		"properties":{"settings":{"type":"array","items":{"$ref":"#/$defs/setting"}}}
	}`)}
	contract, err := parseConfigContract(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := contract.validate(json.RawMessage(`{"settings":[1]}`)); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{`{"settings":[0]}`, `{"settings":[1e1000000]}`, `{"settings":[1e-1000000]}`} {
		if err := contract.validate(json.RawMessage(input)); err == nil || !strings.Contains(err.Error(), "settings") {
			t.Fatalf("missing path for %s: %v", input, err)
		}
	}
	spec.Schema = json.RawMessage(`{"$ref":"https://example.invalid/missing"}`)
	if _, err := parseConfigContract(spec); err == nil || !strings.Contains(err.Error(), "external schema reference") {
		t.Fatalf("remote schema compiled: %v", err)
	}
}
