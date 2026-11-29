package chat

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed moderation_v1.sql
var moderationSchemaV1 string

func ModerationSchemaV1() schema.Component {
	return schema.Component{Name: "chat_moderation", Requires: []string{"chat", "staff_sessions_audit"}, DDL: moderationSchemaV1}
}
