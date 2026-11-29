package matchmaking

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed schema_v1.sql
var schemaV1 string

func SchemaV1() schema.Component {
	return schema.Component{Name: "matchmaking", Requires: []string{"accounts_sessions", "live_topics", "mode_admission"}, DDL: schemaV1}
}
