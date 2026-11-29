package backend

import "github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"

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

func guildRESTOperations() []Operation {
	return []Operation{
		restOperation[GuildDirectoryHookInput, guilds.DirectoryPage]("guilds.directory"),
		restOperation[EmptyOperationInput, *guilds.Guild]("guilds.current"),
		restOperation[GuildCreateHookInput, guilds.Guild]("guilds.create"),
		restOperation[GuildProfileHookInput, guilds.Guild]("guilds.update"),
		restOperation[GuildTargetHookInput, guilds.Guild]("guilds.join"),
		restOperation[GuildMemberHookInput, EmptyOperationInput]("guilds.invite"),
		restOperation[GuildRoleHookInput, EmptyOperationInput]("guilds.change_member_role"),
		restOperation[GuildRosterHookInput, guilds.MemberPage]("guilds.members"),
		restOperation[GuildMemberBatchHookInput, EmptyOperationInput]("guilds.change_members"),
		restOperation[GuildMemberHookInput, EmptyOperationInput]("guilds.remove_member"),
		restOperation[GuildTargetHookInput, EmptyOperationInput]("guilds.delete"),
		restOperation[GuildBanHookInput, EmptyOperationInput]("guilds.ban"),
		restOperation[GuildMemberHookInput, EmptyOperationInput]("guilds.unban"),
		restOperation[GuildPageHookInput, guilds.BanPage]("guilds.bans"),
		restOperation[PageHookInput, guilds.ApplicationPage]("guilds.applications.mine"),
		restOperation[GuildTargetHookInput, guilds.Application]("guilds.applications.submit"),
		restOperation[GuildPageHookInput, guilds.ApplicationPage]("guilds.applications.list"),
		restOperation[GuildApplicationHookInput, EmptyOperationInput]("guilds.applications.withdraw"),
		restOperation[GuildApplicationReviewHookInput, EmptyOperationInput]("guilds.applications.review"),
		restOperation[GuildApplicationBatchReviewHookInput, EmptyOperationInput]("guilds.applications.review_batch"),
	}
}
