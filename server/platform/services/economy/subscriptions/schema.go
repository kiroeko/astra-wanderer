package subscriptions

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed schema_v1.sql
var schemaV1 string

func SchemaV1() schema.Component {
	return schema.Component{Name: "subscriptions", Requires: []string{"accounts_sessions", "platform_identities"}, DDL: schemaV1}
}
