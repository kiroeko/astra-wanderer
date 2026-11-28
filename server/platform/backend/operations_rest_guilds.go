package backend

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
	AccountIDs []string          `json:"account_ids"`
	Action     GuildMemberAction `json:"action"`
}

type GuildCreateHookInput struct {
	Name string `json:"name"`
	Open bool   `json:"open"`
}

// GuildProfileFields describes the public profile fields a member may edit.
type GuildProfileFields = guildProfileFields

type GuildProfileHookInput struct {
	GuildTargetHookInput
	GuildProfileFields
}

type GuildDirectoryHookInput struct {
	PageHookInput
	Search   string `json:"search"`
	Language string `json:"language"`
	Open     string `json:"open"`
	MinSize  int    `json:"min_size"`
	MaxSize  int    `json:"max_size"`
}

type GuildDirectoryPage = guildDirectoryPage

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
		restOperation[GuildDirectoryHookInput, GuildDirectoryPage]("guilds.directory"),
		restOperation[EmptyOperationInput, *Guild]("guilds.current"),
		restOperation[GuildCreateHookInput, Guild]("guilds.create"),
		restOperation[GuildProfileHookInput, Guild]("guilds.update"),
		restOperation[GuildTargetHookInput, Guild]("guilds.join"),
		restOperation[GuildMemberHookInput, EmptyOperationInput]("guilds.invite"),
		restOperation[GuildRoleHookInput, EmptyOperationInput]("guilds.change_member_role"),
		restOperation[GuildRosterHookInput, GuildMemberPage]("guilds.members"),
		restOperation[GuildMemberBatchHookInput, EmptyOperationInput]("guilds.change_members"),
		restOperation[GuildMemberHookInput, EmptyOperationInput]("guilds.remove_member"),
		restOperation[GuildTargetHookInput, EmptyOperationInput]("guilds.delete"),
		restOperation[GuildBanHookInput, EmptyOperationInput]("guilds.ban"),
		restOperation[GuildMemberHookInput, EmptyOperationInput]("guilds.unban"),
		restOperation[GuildPageHookInput, GuildBanPage]("guilds.bans"),
		restOperation[PageHookInput, GuildApplicationPage]("guilds.applications.mine"),
		restOperation[GuildTargetHookInput, GuildApplication]("guilds.applications.submit"),
		restOperation[GuildPageHookInput, GuildApplicationPage]("guilds.applications.list"),
		restOperation[GuildApplicationHookInput, EmptyOperationInput]("guilds.applications.withdraw"),
		restOperation[GuildApplicationReviewHookInput, EmptyOperationInput]("guilds.applications.review"),
		restOperation[GuildApplicationBatchReviewHookInput, EmptyOperationInput]("guilds.applications.review_batch"),
	}
}
