package results

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed room_rewards_v1.sql
var roomRewardsSchemaV1 string

func RewardsSchemaV1() schema.Component {
	return schema.Component{Name: "room_rewards", Requires: []string{"assets", "room_results"}, DDL: roomRewardsSchemaV1}
}
