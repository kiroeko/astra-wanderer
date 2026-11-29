package guilds

import (
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

type PageHookInput = httpapi.PageInput
type EmptyOperationInput = httpapi.EmptyInput

type GuildTargetHookInput struct {
	GuildID string `json:"guild_id"`
}

type GuildMemberHookInput struct {
	GuildTargetHookInput
	AccountID string `json:"account_id"`
}

type GuildRoleHookInput struct {
	GuildMemberHookInput
	Role string `json:"role"`
}

type GuildRosterHookInput struct {
	GuildTargetHookInput
	PageHookInput
	Role string `json:"role"`
}

type GuildMemberBatchHookInput struct {
	GuildTargetHookInput
	AccountIDs []string            `json:"account_ids"`
	Action     guilds.MemberAction `json:"action"`
}

type GuildCreateHookInput struct {
	Name string `json:"name"`
	Open bool   `json:"open"`
}

// GuildProfileHookInput describes the public profile edit planned by the player.
type GuildProfileHookInput struct {
	GuildTargetHookInput
	guilds.ProfileFields
}

type GuildDirectoryHookInput struct {
	PageHookInput
	Search   string `json:"search"`
	Language string `json:"language"`
	Open     string `json:"open"`
	MinSize  int    `json:"min_size"`
	MaxSize  int    `json:"max_size"`
}

type GuildBanHookInput struct {
	GuildTargetHookInput
	AccountIDs      []string `json:"account_ids"`
	DurationSeconds int      `json:"duration_seconds"`
}

type GuildPageHookInput struct {
	GuildTargetHookInput
	PageHookInput
}

type GuildApplicationHookInput struct {
	GuildTargetHookInput
	ApplicationID string `json:"application_id"`
}

type GuildApplicationReviewHookInput struct {
	GuildApplicationHookInput
	Decision string `json:"decision"`
}

type GuildApplicationBatchReviewHookInput struct {
	GuildTargetHookInput
	IDs      []string `json:"application_ids"`
	Decision string   `json:"decision"`
}
