package directory

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed schema_v1.sql
var schemaV1 string

func SchemaV1() schema.Component {
	return schema.Component{Name: "room_directory", Requires: []string{"worlds", "live_topics", "room_results"}, DDL: schemaV1}
}
