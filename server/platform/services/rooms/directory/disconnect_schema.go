package directory

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed disconnect_v1.sql
var disconnectSchemaV1 string

func DisconnectSchemaV1() schema.Component {
	return schema.Component{Name: "room_disconnect", Requires: []string{"room_directory"}, DDL: disconnectSchemaV1}
}
