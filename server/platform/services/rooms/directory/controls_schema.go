package directory

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed controls_v1.sql
var controlsSchemaV1 string

func ControlsSchemaV1() schema.Component {
	return schema.Component{Name: "room_controls", Requires: []string{"room_directory", "staff_sessions_audit"}, DDL: controlsSchemaV1}
}
