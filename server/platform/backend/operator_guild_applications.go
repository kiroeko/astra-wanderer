package backend

import (
	"context"
	"database/sql"
	"net/http"
)

func (a *API) registerOperatorGuildApplicationRoutes() {
	const path = "/v1/admin/guilds/{guild}/applications"
	a.operator("GET "+path, "guilds.read", a.listOperatorGuildApplications)
	a.operator("POST "+path, operatorGuildWrite, a.submitOperatorGuildApplication)
	a.operator("POST "+path+"/batch", operatorGuildWrite, a.submitOperatorGuildApplicationBatch)
	a.operator("PATCH "+path, operatorGuildWrite, a.decideOperatorGuildApplicationBatch)
	a.operator("PATCH "+path+"/{application}", operatorGuildWrite, a.decideOperatorGuildApplication)
}

func (a *API) listOperatorGuildApplications(w http.ResponseWriter, r *http.Request, _ Identity) error {
	guild := r.PathValue("guild")
	if !ValidKey(guild, 64) {
		return ErrInvalid
	}
	after, limit, err := guildApplicationPageQuery(r)
	if err != nil {
		return err
	}
	page, err := a.store.operatorGuildApplications(r.Context(), guild, after, limit)
	return Respond(w, page, err)
}

func (s *Store) operatorGuildApplications(ctx context.Context, guild, after string, limit int) (GuildApplicationPage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return GuildApplicationPage{}, err
	}
	defer tx.Rollback()
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM guilds WHERE id = $1`, guild).Scan(&id); err != nil {
		if IsMissing(err) {
			return GuildApplicationPage{}, ErrNotFound
		}
		return GuildApplicationPage{}, err
	}
	page, err := readGuildApplicationPage(ctx, tx, guild, "", after, limit)
	if err != nil {
		return GuildApplicationPage{}, err
	}
	return page, tx.Commit()
}

func (a *API) submitOperatorGuildApplication(w http.ResponseWriter, r *http.Request, actor Identity) error {
	guild := r.PathValue("guild")
	var input struct {
		Account string `json:"account_id"`
		Reason  string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if !ValidKey(guild, 64) || !ValidKey(input.Account, 64) {
		return ErrInvalid
	}
	audit := struct {
		Account string `json:"account_id"`
	}{input.Account}
	ctx := r.Context()
	application, err := recordOperatorChange(ctx, a.store, actor, operatorGuildWrite, r.Header.Get("Idempotency-Key"),
		"submit_guild_application", guild, input.Reason, audit, func(tx *sql.Tx) (GuildApplication, error) {
			if err := lockOperatorGuildApplicationChange(ctx, tx, actor, guild, []string{input.Account}, true); err != nil {
				return GuildApplication{}, err
			}
			return submitGuildApplication(ctx, tx, guild, input.Account)
		})
	return Respond(w, application, err)
}

func (a *API) decideOperatorGuildApplication(w http.ResponseWriter, r *http.Request, actor Identity) error {
	guild, id := r.PathValue("guild"), r.PathValue("application")
	var input struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if !ValidKey(guild, 64) || !ValidKey(id, 64) || (input.Decision != "approve" && input.Decision != "reject") {
		return ErrInvalid
	}
	audit := struct {
		Application string `json:"application_id"`
		Decision    string `json:"decision"`
	}{id, input.Decision}
	ctx := r.Context()
	_, err := recordOperatorChange(ctx, a.store, actor, operatorGuildWrite, r.Header.Get("Idempotency-Key"),
		"decide_guild_application", guild, input.Reason, audit, func(tx *sql.Tx) (struct{}, error) {
			// Applicant identity is fixed. Read it before taking any locks so
			// decisions share the account-before-guild order with player joins.
			account, err := readGuildApplicationAccount(ctx, tx, guild, id)
			if err != nil {
				return struct{}{}, err
			}
			if err := lockOperatorGuildApplicationChange(ctx, tx, actor, guild, []string{account}, input.Decision == "approve"); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, decideGuildApplication(ctx, tx, guild, id, account, input.Decision)
		})
	return emptyResponse(w, err)
}

func lockOperatorGuildApplicationChange(ctx context.Context, tx *sql.Tx, actor Identity, guild string, applicants []string, admit bool) error {
	// The audit record references the actor as well. Hold both account locks
	// in order before locking the guild, regardless of who filed the request.
	accounts := orderedGuildApplicationAccounts(actor.ID, applicants)
	var err error
	if admit {
		err = lockOperatorGuildAccounts(ctx, tx, accounts)
	} else {
		// A pending application may be rejected even after its applicant is banned.
		err = lockAccounts(ctx, tx, accounts...)
	}
	if err != nil {
		return err
	}
	if err := requireOperatorPermissions(ctx, tx, actor, operatorGuildWrite); err != nil {
		return err
	}
	_, err = lockGuild(ctx, tx, guild)
	return err
}
