package inbox

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed schema_v1.sql
var schemaV1 string

func SchemaV1() schema.Component {
	return schema.Component{Name: "inbox", Requires: []string{"accounts_sessions", "live_topics"}, DDL: schemaV1}
}
