package backend

import (
	"context"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func (a *API) registerGuildRoutes() {
	a.registerGuildApplicationRoutes()
	a.registerGuildBanRoutes()
	a.Protect("GET /v1/guilds", a.readGuildDirectory)
	a.Protect("PATCH /v1/guilds/{guild}", a.patchGuildProfile)
	a.Protect("GET /v1/guilds/current", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		guild, err := runGameREST(a, r, user, "guilds.current", EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) (*guilds.Guild, error) {
				return a.store.Guilds.Current(ctx, user.ID)
			})
		return Respond(w, struct {
			Guild *guilds.Guild `json:"guild"`
		}{guild}, err)
	})
	a.Protect("POST /v1/guilds", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input GuildCreateHookInput
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		guild, err := runGameREST(a, r, user, "guilds.create", input, func(ctx context.Context, projected GuildCreateHookInput) (guilds.Guild, error) {
			return a.store.Guilds.Create(ctx, user.ID, projected.Name, projected.Open)
		})
		return Respond(w, guild, err)
	})
	a.Protect("POST /v1/guilds/{guild}/join", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		target := GuildTargetHookInput{r.PathValue("guild")}
		guild, err := runGameREST(a, r, user, "guilds.join", target, func(ctx context.Context, projected GuildTargetHookInput) (guilds.Guild, error) {
			if projected != target {
				return guilds.Guild{}, ErrInvalid
			}
			return a.store.Guilds.Join(ctx, target.GuildID, user.ID)
		})
		return Respond(w, guild, err)
	})
	a.Protect("POST /v1/guilds/{guild}/invites", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Account string `json:"account_id"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		target := GuildMemberHookInput{GuildTargetHookInput{r.PathValue("guild")}, input.Account}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.invite", target,
			func(ctx context.Context, projected GuildMemberHookInput) error {
				if projected != target {
					return ErrInvalid
				}
				return a.store.Guilds.Invite(ctx, target.GuildID, user.ID, target.AccountID)
			}))
	})
	a.Protect("GET /v1/guilds/{guild}/members", a.readPlayerGuildMembers)
	a.Protect("POST /v1/guilds/{guild}/members/batch", a.changePlayerGuildMembers)
	a.Protect("PATCH /v1/guilds/{guild}/members/{account}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Role string `json:"role"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		if input.Role == "" {
			return ErrInvalid
		}
		target := GuildMemberHookInput{GuildTargetHookInput{r.PathValue("guild")}, r.PathValue("account")}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.change_member_role", GuildRoleHookInput{target, input.Role},
			func(ctx context.Context, projected GuildRoleHookInput) error {
				if projected.GuildMemberHookInput != target || projected.Role == "" {
					return ErrInvalid
				}
				return a.store.Guilds.EditMember(ctx, target.GuildID, user.ID, target.AccountID, projected.Role)
			}))
	})
	a.Protect("DELETE /v1/guilds/{guild}/members/{account}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		target := GuildMemberHookInput{GuildTargetHookInput{r.PathValue("guild")}, r.PathValue("account")}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.remove_member", target,
			func(ctx context.Context, projected GuildMemberHookInput) error {
				if projected != target {
					return ErrInvalid
				}
				return a.store.Guilds.EditMember(ctx, target.GuildID, user.ID, target.AccountID, "")
			}))
	})
	a.Protect("DELETE /v1/guilds/{guild}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		target := GuildTargetHookInput{r.PathValue("guild")}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.delete", target,
			func(ctx context.Context, projected GuildTargetHookInput) error {
				if projected != target {
					return ErrInvalid
				}
				return a.store.Guilds.DeleteOwned(ctx, target.GuildID, user.ID)
			}))
	})
}
