package inbox

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed online_v1.sql
var onlineSchemaV1 string

func OnlineSchemaV1() schema.Component {
	return schema.Component{Name: "online_notifications", Requires: []string{"accounts_sessions", "live_topics"}, DDL: onlineSchemaV1}
}
