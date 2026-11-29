package identity

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed provider_v1.sql
var providerSchemaV1 string

func ProviderSchemaV1() schema.Component {
	return schema.Component{Name: "platform_identities", Requires: []string{"accounts_sessions"}, DDL: providerSchemaV1}
}
