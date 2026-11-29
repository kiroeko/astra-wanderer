package scoreboards

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed character_participants_v1.sql
var characterParticipantsSchemaV1 string

func CharacterParticipantsSchemaV1() schema.Component {
	return schema.Component{Name: "character_scoreboard_participants", Requires: []string{"characters", "scoreboards"}, DDL: characterParticipantsSchemaV1}
}
