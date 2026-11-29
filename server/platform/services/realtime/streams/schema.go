package streams

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed schema_v1.sql
var schemaV1 string

func SchemaV1() schema.Component {
	return schema.Component{Name: "realtime_streams", Requires: []string{"accounts_sessions", "live_topics"}, DDL: schemaV1}
}
