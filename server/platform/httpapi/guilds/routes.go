// Package guilds mounts player and operator guild features with their own policies.
package guilds

import (
	"errors"

	guildapp "github.com/kiroeko/astra-wanderer/server/platform/application/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

const operatorGuildWrite = guildapp.WritePermission
const operatorGuildDelete = guildapp.DeletePermission

type PlayerOperations struct {
	Directory           httpapi.GameOperation[GuildDirectoryHookInput, guilds.DirectoryPage]
	Current             httpapi.GameOperation[EmptyOperationInput, *guilds.Guild]
	Create              httpapi.GameOperation[GuildCreateHookInput, guilds.Guild]
	Update              httpapi.GameOperation[GuildProfileHookInput, guilds.Guild]
	Join                httpapi.GameOperation[GuildTargetHookInput, guilds.Guild]
	Invite              httpapi.GameChange[GuildMemberHookInput]
	ChangeMemberRole    httpapi.GameChange[GuildRoleHookInput]
	Members             httpapi.GameOperation[GuildRosterHookInput, guilds.MemberPage]
	ChangeMembers       httpapi.GameChange[GuildMemberBatchHookInput]
	RemoveMember        httpapi.GameChange[GuildMemberHookInput]
	Delete              httpapi.GameChange[GuildTargetHookInput]
	Ban                 httpapi.GameChange[GuildBanHookInput]
	Unban               httpapi.GameChange[GuildMemberHookInput]
	Bans                httpapi.GameOperation[GuildPageHookInput, guilds.BanPage]
	OwnApplications     httpapi.GameOperation[PageHookInput, guilds.ApplicationPage]
	SubmitApplication   httpapi.GameOperation[GuildTargetHookInput, guilds.Application]
	Applications        httpapi.GameOperation[GuildPageHookInput, guilds.ApplicationPage]
	WithdrawApplication httpapi.GameChange[GuildApplicationHookInput]
	ReviewApplication   httpapi.GameChange[GuildApplicationReviewHookInput]
	ReviewApplications  httpapi.GameChange[GuildApplicationBatchReviewHookInput]
}

type endpoints struct {
	store    *guilds.Repository
	commands *guildapp.UseCases
	player   httpapi.Player
	operator httpapi.Operator
	ops      PlayerOperations
}

func RegisterPlayer(player httpapi.Player, store *guilds.Repository, commands *guildapp.UseCases, operations PlayerOperations) error {
	if player == nil || store == nil || commands == nil {
		return errors.New("guilds require player authentication, a guild repository and guild use cases")
	}
	api := endpoints{player: player, store: store, commands: commands, ops: operations}
	api.registerGuildRoutes()
	return nil
}

func RegisterOperator(operator httpapi.Operator, store *guilds.Repository, commands *guildapp.UseCases) error {
	if operator == nil || store == nil || commands == nil {
		return errors.New("guild administration requires authorization, a guild repository and guild use cases")
	}
	api := endpoints{operator: operator, store: store, commands: commands}
	api.registerOperatorGuildReadRoutes()
	api.registerOperatorGuildWriteRoutes()
	api.registerOperatorGuildApplicationRoutes()
	api.registerOperatorGuildBanRoutes()
	return nil
}

func parseKeysetCursor(scope, cursor string) (string, error) {
	return httpjson.KeysetCursor(scope, cursor, 64)
}
