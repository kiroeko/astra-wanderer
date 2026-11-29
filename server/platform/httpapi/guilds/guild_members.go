package guilds

import (
	"context"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (a endpoints) readPlayerGuildMembers(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	query, limit, err := httpjson.KeysetPageQuery(r, "role")
	if err != nil {
		return err
	}
	input := GuildRosterHookInput{GuildTargetHookInput{r.PathValue("guild")}, PageHookInput{query.Get("after"), limit}, query.Get("role")}
	page, err := a.ops.Members.Invoke(r.Context(), actor, input,
		func(ctx context.Context, projected GuildRosterHookInput) (guilds.MemberPage, error) {
			if projected.GuildTargetHookInput != input.GuildTargetHookInput || projected.Role != input.Role {
				return guilds.MemberPage{}, guilds.ErrInvalid
			}
			return a.store.Members(ctx, input.GuildID, actor.ID, input.Role, projected.Cursor, projected.Limit)
		})
	return httpjson.OK(w, page, err)
}

func (a endpoints) changePlayerGuildMembers(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	var body struct {
		AccountIDs []string            `json:"account_ids"`
		Action     guilds.MemberAction `json:"action"`
	}
	if err := httpjson.Read(w, r, &body); err != nil {
		return err
	}
	input := GuildMemberBatchHookInput{GuildTargetHookInput{r.PathValue("guild")}, body.AccountIDs, body.Action}
	return httpjson.NoContent(w, a.ops.ChangeMembers.Invoke(r.Context(), actor, input,
		func(ctx context.Context, projected GuildMemberBatchHookInput) error {
			if projected.GuildTargetHookInput != input.GuildTargetHookInput || !slices.Equal(projected.AccountIDs, input.AccountIDs) ||
				projected.Action != input.Action {
				return guilds.ErrInvalid
			}
			return a.store.ChangeMembers(ctx, input.GuildID, actor.ID, input.AccountIDs, input.Action)
		}))
}
