package guilds

import (
	"context"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (a endpoints) patchGuildProfile(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		guilds.ProfileFields
		Revision string `json:"revision"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	guild := r.PathValue("guild")
	revision, err := strconv.ParseInt(input.Revision, 10, 64)
	if !keys.Valid(guild, 64) || err != nil || revision < 1 || strconv.FormatInt(revision, 10) != input.Revision || input.Empty() {
		return guilds.ErrInvalid
	}
	if err := input.Validate(); err != nil {
		return err
	}
	operation := GuildProfileHookInput{GuildTargetHookInput{guild}, input.ProfileFields}
	result, err := a.ops.Update.Invoke(r.Context(), user, operation,
		func(ctx context.Context, projected GuildProfileHookInput) (guilds.Guild, error) {
			if projected.GuildID != guild || projected.Empty() || projected.Validate() != nil {
				return guilds.Guild{}, guilds.ErrInvalid
			}
			return a.store.UpdateProfile(ctx, guild, user.ID, input.Revision, projected.ProfileFields)
		})
	return httpjson.OK(w, result, err)
}
