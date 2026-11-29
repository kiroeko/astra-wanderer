package storage

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed operator_v1.sql
var operatorSchemaV1 string

func OperatorSchemaV1() schema.Component {
	return schema.Component{Name: "operator_storage", Requires: []string{"storage", "staff_sessions_audit"}, DDL: operatorSchemaV1}
}
