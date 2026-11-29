package backend

import (
	"context"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func guildApplicationPageQuery(r *http.Request) (after string, limit int, err error) {
	query, limit, err := keysetPageQuery(r)
	return query.Get("after"), limit, err
}

func (a *API) registerGuildApplicationRoutes() {
	const own = "/v1/guilds/applications"
	const collection = "/v1/guilds/{guild}/applications"
	const item = collection + "/{application}"
	a.Protect("GET "+own, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		after, limit, err := guildApplicationPageQuery(r)
		if err != nil {
			return err
		}
		page, err := runGameREST(a, r, user, "guilds.applications.mine", PageHookInput{after, limit},
			func(ctx context.Context, projected PageHookInput) (guilds.ApplicationPage, error) {
				return a.store.Guilds.AccountApplications(ctx, user.ID, projected.Cursor, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("POST "+collection, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		id := r.PathValue("guild")
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		target := GuildTargetHookInput{id}
		application, err := runGameREST(a, r, user, "guilds.applications.submit", target,
			func(ctx context.Context, projected GuildTargetHookInput) (guilds.Application, error) {
				if projected != target {
					return guilds.Application{}, ErrInvalid
				}
				return a.store.Guilds.SubmitApplication(ctx, id, user.ID)
			})
		return Respond(w, application, err)
	})
	a.Protect("GET "+collection, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		id := r.PathValue("guild")
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		after, limit, err := guildApplicationPageQuery(r)
		if err != nil {
			return err
		}
		target := GuildTargetHookInput{id}
		page, err := runGameREST(a, r, user, "guilds.applications.list", GuildPageHookInput{target, PageHookInput{after, limit}},
			func(ctx context.Context, projected GuildPageHookInput) (guilds.ApplicationPage, error) {
				if projected.GuildTargetHookInput != target {
					return guilds.ApplicationPage{}, ErrInvalid
				}
				return a.store.Guilds.ReviewableApplications(ctx, id, user.ID, projected.Cursor, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("PATCH "+collection, a.reviewGuildApplicationBatch)
	a.Protect("DELETE "+item, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		guild, id := r.PathValue("guild"), r.PathValue("application")
		if !ValidKey(guild, 64) || !ValidKey(id, 64) {
			return ErrInvalid
		}
		target := GuildApplicationHookInput{GuildTargetHookInput{guild}, id}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.applications.withdraw", target,
			func(ctx context.Context, projected GuildApplicationHookInput) error {
				if projected != target {
					return ErrInvalid
				}
				return a.store.Guilds.WithdrawApplication(ctx, guild, id, user.ID)
			}))
	})
	a.Protect("PATCH "+item, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		guild, id := r.PathValue("guild"), r.PathValue("application")
		if !ValidKey(guild, 64) || !ValidKey(id, 64) {
			return ErrInvalid
		}
		var input struct {
			Decision string `json:"decision"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		target := GuildApplicationHookInput{GuildTargetHookInput{guild}, id}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "guilds.applications.review", GuildApplicationReviewHookInput{target, input.Decision},
			func(ctx context.Context, projected GuildApplicationReviewHookInput) error {
				if projected.GuildApplicationHookInput != target {
					return ErrInvalid
				}
				return a.store.Guilds.ReviewApplication(ctx, user.ID, guild, id, projected.Decision)
			}))
	})
}
