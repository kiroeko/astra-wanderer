package tournaments

import (
	_ "embed"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed reward_delivery_v1.sql
var rewardDeliverySchemaV1 string

func RewardDeliverySchemaV1() schema.Component {
	return schema.Component{Name: "tournament_rewards", Requires: []string{"tournaments", "room_rewards"}, DDL: rewardDeliverySchemaV1}
}
