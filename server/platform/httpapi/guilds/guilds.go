package guilds

import (
	"context"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (a endpoints) registerGuildRoutes() {
	a.registerGuildApplicationRoutes()
	a.registerGuildBanRoutes()
	a.player("GET /v1/guilds", a.readGuildDirectory)
	a.player("PATCH /v1/guilds/{guild}", a.patchGuildProfile)
	a.player("GET /v1/guilds/current", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		guild, err := a.ops.Current.Invoke(r.Context(), user, EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) (*guilds.Guild, error) {
				return a.store.Current(ctx, user.ID)
			})
		return httpjson.OK(w, struct {
			Guild *guilds.Guild `json:"guild"`
		}{guild}, err)
	})
	a.player("POST /v1/guilds", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input GuildCreateHookInput
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		guild, err := a.ops.Create.Invoke(r.Context(), user, input, func(ctx context.Context, projected GuildCreateHookInput) (guilds.Guild, error) {
			return a.store.Create(ctx, user.ID, projected.Name, projected.Open)
		})
		return httpjson.OK(w, guild, err)
	})
	a.player("POST /v1/guilds/{guild}/join", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		target := GuildTargetHookInput{r.PathValue("guild")}
		guild, err := a.ops.Join.Invoke(r.Context(), user, target, func(ctx context.Context, projected GuildTargetHookInput) (guilds.Guild, error) {
			if projected != target {
				return guilds.Guild{}, guilds.ErrInvalid
			}
			return a.store.Join(ctx, target.GuildID, user.ID)
		})
		return httpjson.OK(w, guild, err)
	})
	a.player("POST /v1/guilds/{guild}/invites", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			Account string `json:"account_id"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		target := GuildMemberHookInput{GuildTargetHookInput{r.PathValue("guild")}, input.Account}
		return httpjson.NoContent(w, a.ops.Invite.Invoke(r.Context(), user, target,
			func(ctx context.Context, projected GuildMemberHookInput) error {
				if projected != target {
					return guilds.ErrInvalid
				}
				return a.store.Invite(ctx, target.GuildID, user.ID, target.AccountID)
			}))
	})
	a.player("GET /v1/guilds/{guild}/members", a.readPlayerGuildMembers)
	a.player("POST /v1/guilds/{guild}/members/batch", a.changePlayerGuildMembers)
	a.player("PATCH /v1/guilds/{guild}/members/{account}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			Role string `json:"role"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		if input.Role == "" {
			return guilds.ErrInvalid
		}
		target := GuildMemberHookInput{GuildTargetHookInput{r.PathValue("guild")}, r.PathValue("account")}
		return httpjson.NoContent(w, a.ops.ChangeMemberRole.Invoke(r.Context(), user, GuildRoleHookInput{target, input.Role},
			func(ctx context.Context, projected GuildRoleHookInput) error {
				if projected.GuildMemberHookInput != target || projected.Role == "" {
					return guilds.ErrInvalid
				}
				return a.store.EditMember(ctx, target.GuildID, user.ID, target.AccountID, projected.Role)
			}))
	})
	a.player("DELETE /v1/guilds/{guild}/members/{account}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		target := GuildMemberHookInput{GuildTargetHookInput{r.PathValue("guild")}, r.PathValue("account")}
		return httpjson.NoContent(w, a.ops.RemoveMember.Invoke(r.Context(), user, target,
			func(ctx context.Context, projected GuildMemberHookInput) error {
				if projected != target {
					return guilds.ErrInvalid
				}
				return a.store.EditMember(ctx, target.GuildID, user.ID, target.AccountID, "")
			}))
	})
	a.player("DELETE /v1/guilds/{guild}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		target := GuildTargetHookInput{r.PathValue("guild")}
		return httpjson.NoContent(w, a.ops.Delete.Invoke(r.Context(), user, target,
			func(ctx context.Context, projected GuildTargetHookInput) error {
				if projected != target {
					return guilds.ErrInvalid
				}
				return a.store.DeleteOwned(ctx, target.GuildID, user.ID)
			}))
	})
}
