package staff

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed management_v1.sql
var managementSchemaV1 string

func ManagementSchemaV1() schema.Component {
	return schema.Component{Name: "staff_account_management", Requires: []string{"staff_sessions_audit"}, DDL: managementSchemaV1}
}
