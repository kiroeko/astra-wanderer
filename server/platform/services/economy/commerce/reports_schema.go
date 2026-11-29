package commerce

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed reports_v1.sql
var reportsSchemaV1 string

func ReportsSchemaV1() schema.Component {
	return schema.Component{Name: "commerce_reports", Requires: []string{"commerce", "subscriptions"}, DDL: reportsSchemaV1}
}
