package storage

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed save_slots_v1.sql
var saveSlotsSchemaV1 string

func SaveSlotsSchemaV1() schema.Component {
	return schema.Component{Name: "account_save_slots", Requires: []string{"accounts_sessions"}, DDL: saveSlotsSchemaV1}
}
