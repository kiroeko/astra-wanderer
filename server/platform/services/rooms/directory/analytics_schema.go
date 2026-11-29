package directory

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed analytics_v1.sql
var analyticsSchemaV1 string

func AnalyticsSchemaV1() schema.Component {
	return schema.Component{Name: "room_analytics", Requires: []string{"room_directory", "analytics"}, DDL: analyticsSchemaV1}
}
