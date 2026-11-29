package backend

import (
	"context"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func (a *API) patchGuildProfile(w http.ResponseWriter, r *http.Request, user Identity) error {
	var input struct {
		guilds.ProfileFields
		Revision string `json:"revision"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	guild := r.PathValue("guild")
	revision, err := strconv.ParseInt(input.Revision, 10, 64)
	if !ValidKey(guild, 64) || err != nil || revision < 1 || strconv.FormatInt(revision, 10) != input.Revision || input.Empty() {
		return ErrInvalid
	}
	if err := input.Validate(); err != nil {
		return err
	}
	operation := GuildProfileHookInput{GuildTargetHookInput{guild}, input.ProfileFields}
	result, err := runGameREST(a, r, user, "guilds.update", operation,
		func(ctx context.Context, projected GuildProfileHookInput) (guilds.Guild, error) {
			if projected.GuildID != guild || projected.Empty() || projected.Validate() != nil {
				return guilds.Guild{}, ErrInvalid
			}
			return a.store.Guilds.UpdateProfile(ctx, guild, user.ID, input.Revision, projected.ProfileFields)
		})
	return Respond(w, result, err)
}
