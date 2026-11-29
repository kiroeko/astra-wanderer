package guilds

import (
	"context"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func guildApplicationPageQuery(r *http.Request) (after string, limit int, err error) {
	query, limit, err := httpjson.KeysetPageQuery(r)
	return query.Get("after"), limit, err
}

func (a endpoints) registerGuildApplicationRoutes() {
	const own = "/v1/guilds/applications"
	const collection = "/v1/guilds/{guild}/applications"
	const item = collection + "/{application}"
	a.player("GET "+own, func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		after, limit, err := guildApplicationPageQuery(r)
		if err != nil {
			return err
		}
		page, err := a.ops.OwnApplications.Invoke(r.Context(), user, PageHookInput{after, limit},
			func(ctx context.Context, projected PageHookInput) (guilds.ApplicationPage, error) {
				return a.store.AccountApplications(ctx, user.ID, projected.Cursor, projected.Limit)
			})
		return httpjson.OK(w, page, err)
	})
	a.player("POST "+collection, func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		id := r.PathValue("guild")
		if !keys.Valid(id, 64) {
			return guilds.ErrInvalid
		}
		target := GuildTargetHookInput{id}
		application, err := a.ops.SubmitApplication.Invoke(r.Context(), user, target,
			func(ctx context.Context, projected GuildTargetHookInput) (guilds.Application, error) {
				if projected != target {
					return guilds.Application{}, guilds.ErrInvalid
				}
				return a.store.SubmitApplication(ctx, id, user.ID)
			})
		return httpjson.OK(w, application, err)
	})
	a.player("GET "+collection, func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		id := r.PathValue("guild")
		if !keys.Valid(id, 64) {
			return guilds.ErrInvalid
		}
		after, limit, err := guildApplicationPageQuery(r)
		if err != nil {
			return err
		}
		target := GuildTargetHookInput{id}
		page, err := a.ops.Applications.Invoke(r.Context(), user, GuildPageHookInput{target, PageHookInput{after, limit}},
			func(ctx context.Context, projected GuildPageHookInput) (guilds.ApplicationPage, error) {
				if projected.GuildTargetHookInput != target {
					return guilds.ApplicationPage{}, guilds.ErrInvalid
				}
				return a.store.ReviewableApplications(ctx, id, user.ID, projected.Cursor, projected.Limit)
			})
		return httpjson.OK(w, page, err)
	})
	a.player("PATCH "+collection, a.reviewGuildApplicationBatch)
	a.player("DELETE "+item, func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		guild, id := r.PathValue("guild"), r.PathValue("application")
		if !keys.Valid(guild, 64) || !keys.Valid(id, 64) {
			return guilds.ErrInvalid
		}
		target := GuildApplicationHookInput{GuildTargetHookInput{guild}, id}
		return httpjson.NoContent(w, a.ops.WithdrawApplication.Invoke(r.Context(), user, target,
			func(ctx context.Context, projected GuildApplicationHookInput) error {
				if projected != target {
					return guilds.ErrInvalid
				}
				return a.store.WithdrawApplication(ctx, guild, id, user.ID)
			}))
	})
	a.player("PATCH "+item, func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		guild, id := r.PathValue("guild"), r.PathValue("application")
		if !keys.Valid(guild, 64) || !keys.Valid(id, 64) {
			return guilds.ErrInvalid
		}
		var input struct {
			Decision string `json:"decision"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		target := GuildApplicationHookInput{GuildTargetHookInput{guild}, id}
		return httpjson.NoContent(w, a.ops.ReviewApplication.Invoke(r.Context(), user, GuildApplicationReviewHookInput{target, input.Decision},
			func(ctx context.Context, projected GuildApplicationReviewHookInput) error {
				if projected.GuildApplicationHookInput != target {
					return guilds.ErrInvalid
				}
				return a.store.ReviewApplication(ctx, user.ID, guild, id, projected.Decision)
			}))
	})
}
