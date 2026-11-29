package backend

import (
	"context"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func (a *API) readPlayerGuildMembers(w http.ResponseWriter, r *http.Request, actor Identity) error {
	query, limit, err := keysetPageQuery(r, "role")
	if err != nil {
		return err
	}
	input := GuildRosterHookInput{GuildTargetHookInput{r.PathValue("guild")}, PageHookInput{query.Get("after"), limit}, query.Get("role")}
	page, err := runGameREST(a, r, actor, "guilds.members", input,
		func(ctx context.Context, projected GuildRosterHookInput) (guilds.MemberPage, error) {
			if projected.GuildTargetHookInput != input.GuildTargetHookInput || projected.Role != input.Role {
				return guilds.MemberPage{}, ErrInvalid
			}
			return a.store.Guilds.Members(ctx, input.GuildID, actor.ID, input.Role, projected.Cursor, projected.Limit)
		})
	return Respond(w, page, err)
}

func (a *API) changePlayerGuildMembers(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var body struct {
		AccountIDs []string            `json:"account_ids"`
		Action     guilds.MemberAction `json:"action"`
	}
	if err := ReadJSON(w, r, &body); err != nil {
		return err
	}
	input := GuildMemberBatchHookInput{GuildTargetHookInput{r.PathValue("guild")}, body.AccountIDs, body.Action}
	return emptyResponse(w, runGameRESTEmpty(a, r, actor, "guilds.change_members", input,
		func(ctx context.Context, projected GuildMemberBatchHookInput) error {
			if projected.GuildTargetHookInput != input.GuildTargetHookInput || !slices.Equal(projected.AccountIDs, input.AccountIDs) ||
				projected.Action != input.Action {
				return ErrInvalid
			}
			return a.store.Guilds.ChangeMembers(ctx, input.GuildID, actor.ID, input.AccountIDs, input.Action)
		}))
}
