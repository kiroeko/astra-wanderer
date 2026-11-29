package identity

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed email_v1.sql
var emailSchemaV1 string

func EmailSchemaV1() schema.Component {
	return schema.Component{Name: "account_email", Requires: []string{"accounts_sessions"}, DDL: emailSchemaV1}
}
