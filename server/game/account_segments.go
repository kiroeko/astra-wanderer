package game

import "github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"

// AccountSegments supplies the game's account audiences to each host at startup.
func AccountSegments() []configs.SegmentDefinition {
	return []configs.SegmentDefinition{
		{
			ID:          "character-owners",
			Description: "已创建至少一个角色的玩家账号。",
			Predicate:   "EXISTS (SELECT 1 FROM characters c WHERE c.account_id = a.id)",
		},
		{
			ID:          "guest-players",
			Description: "仍使用游客身份登录的玩家账号。",
			Predicate:   "a.guest",
		},
		{
			ID:          "recent-players",
			Description: "最近七天注册的玩家账号。",
			Predicate:   "a.created_at >= segment_time.as_of - INTERVAL '168 hours'",
		},
	}
}
