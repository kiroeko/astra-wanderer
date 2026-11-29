package backend

import (
	guildhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

type GuildTargetHookInput = guildhttp.GuildTargetHookInput
type GuildMemberHookInput = guildhttp.GuildMemberHookInput
type GuildRoleHookInput = guildhttp.GuildRoleHookInput
type GuildRosterHookInput = guildhttp.GuildRosterHookInput
type GuildMemberBatchHookInput = guildhttp.GuildMemberBatchHookInput
type GuildCreateHookInput = guildhttp.GuildCreateHookInput
type GuildProfileHookInput = guildhttp.GuildProfileHookInput
type GuildDirectoryHookInput = guildhttp.GuildDirectoryHookInput
type GuildBanHookInput = guildhttp.GuildBanHookInput
type GuildPageHookInput = guildhttp.GuildPageHookInput
type GuildApplicationHookInput = guildhttp.GuildApplicationHookInput
type GuildApplicationReviewHookInput = guildhttp.GuildApplicationReviewHookInput
type GuildApplicationBatchReviewHookInput = guildhttp.GuildApplicationBatchReviewHookInput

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
