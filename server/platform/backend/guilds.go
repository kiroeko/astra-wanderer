package backend

import (
	guildapp "github.com/kiroeko/astra-wanderer/server/platform/application/guilds"
	guildhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func (a *API) registerGuildRoutes() error {
	commands, err := guildapp.New(a.store.db)
	if err != nil {
		return err
	}
	if err := guildhttp.RegisterPlayer(a.Protect, &a.store.Guilds, commands, guildhttp.PlayerOperations{
		Directory:           bindGameOperation[GuildDirectoryHookInput, guilds.DirectoryPage](a, "guilds.directory"),
		Current:             bindGameOperation[EmptyOperationInput, *guilds.Guild](a, "guilds.current"),
		Create:              bindGameOperation[GuildCreateHookInput, guilds.Guild](a, "guilds.create"),
		Update:              bindGameOperation[GuildProfileHookInput, guilds.Guild](a, "guilds.update"),
		Join:                bindGameOperation[GuildTargetHookInput, guilds.Guild](a, "guilds.join"),
		Invite:              bindGameChange[GuildMemberHookInput](a, "guilds.invite"),
		ChangeMemberRole:    bindGameChange[GuildRoleHookInput](a, "guilds.change_member_role"),
		Members:             bindGameOperation[GuildRosterHookInput, guilds.MemberPage](a, "guilds.members"),
		ChangeMembers:       bindGameChange[GuildMemberBatchHookInput](a, "guilds.change_members"),
		RemoveMember:        bindGameChange[GuildMemberHookInput](a, "guilds.remove_member"),
		Delete:              bindGameChange[GuildTargetHookInput](a, "guilds.delete"),
		Ban:                 bindGameChange[GuildBanHookInput](a, "guilds.ban"),
		Unban:               bindGameChange[GuildMemberHookInput](a, "guilds.unban"),
		Bans:                bindGameOperation[GuildPageHookInput, guilds.BanPage](a, "guilds.bans"),
		OwnApplications:     bindGameOperation[PageHookInput, guilds.ApplicationPage](a, "guilds.applications.mine"),
		SubmitApplication:   bindGameOperation[GuildTargetHookInput, guilds.Application](a, "guilds.applications.submit"),
		Applications:        bindGameOperation[GuildPageHookInput, guilds.ApplicationPage](a, "guilds.applications.list"),
		WithdrawApplication: bindGameChange[GuildApplicationHookInput](a, "guilds.applications.withdraw"),
		ReviewApplication:   bindGameChange[GuildApplicationReviewHookInput](a, "guilds.applications.review"),
		ReviewApplications:  bindGameChange[GuildApplicationBatchReviewHookInput](a, "guilds.applications.review_batch"),
	}); err != nil {
		return err
	}
	return guildhttp.RegisterOperator(a.operator, &a.store.Guilds, commands)
}
