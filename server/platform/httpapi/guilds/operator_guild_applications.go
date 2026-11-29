package guilds

import (
	"database/sql"
	"net/http"

	guildapp "github.com/kiroeko/astra-wanderer/server/platform/application/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (a endpoints) registerOperatorGuildApplicationRoutes() {
	const path = "/v1/admin/guilds/{guild}/applications"
	a.operator("GET "+path, "guilds.read", a.listOperatorGuildApplications)
	a.operator("POST "+path, operatorGuildWrite, a.submitOperatorGuildApplication)
	a.operator("POST "+path+"/batch", operatorGuildWrite, a.submitOperatorGuildApplicationBatch)
	a.operator("PATCH "+path, operatorGuildWrite, a.decideOperatorGuildApplicationBatch)
	a.operator("PATCH "+path+"/{application}", operatorGuildWrite, a.decideOperatorGuildApplication)
}

func (a endpoints) listOperatorGuildApplications(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
	guild := r.PathValue("guild")
	if !keys.Valid(guild, 64) {
		return guilds.ErrInvalid
	}
	after, limit, err := guildApplicationPageQuery(r)
	if err != nil {
		return err
	}
	page, err := a.store.OperatorApplications(r.Context(), guild, after, limit)
	return httpjson.OK(w, page, err)
}

func (a endpoints) submitOperatorGuildApplication(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	guild := r.PathValue("guild")
	var input struct {
		Account string `json:"account_id"`
		Reason  string `json:"reason"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	if !keys.Valid(guild, 64) || !keys.Valid(input.Account, 64) {
		return guilds.ErrInvalid
	}
	audit := struct {
		Account string `json:"account_id"`
	}{input.Account}
	ctx := r.Context()
	application, err := guildapp.RecordApplicationChange(ctx, a.commands, actor, "submit_guild_application", guild, r.Header.Get("Idempotency-Key"), input.Reason, audit, func(tx *sql.Tx) (guilds.Application, error) {
		if err := guildapp.LockApplicationChange(ctx, tx, actor, guild, []string{input.Account}, true); err != nil {
			return guilds.Application{}, err
		}
		return a.store.SubmitApplicationTx(ctx, tx, guild, input.Account)
	})
	return httpjson.OK(w, application, err)
}

func (a endpoints) decideOperatorGuildApplication(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	guild, id := r.PathValue("guild"), r.PathValue("application")
	var input struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	if !keys.Valid(guild, 64) || !keys.Valid(id, 64) || (input.Decision != "approve" && input.Decision != "reject") {
		return guilds.ErrInvalid
	}
	audit := struct {
		Application string `json:"application_id"`
		Decision    string `json:"decision"`
	}{id, input.Decision}
	ctx := r.Context()
	_, err := guildapp.RecordApplicationChange(ctx, a.commands, actor, "decide_guild_application", guild, r.Header.Get("Idempotency-Key"), input.Reason, audit, func(tx *sql.Tx) (struct{}, error) {
		// Applicant identity is fixed. Read it before taking any locks so
		// decisions share the account-before-guild order with player joins.
		account, err := guilds.ApplicationAccount(ctx, tx, guild, id)
		if err != nil {
			return struct{}{}, err
		}
		if err := guildapp.LockApplicationChange(ctx, tx, actor, guild, []string{account}, input.Decision == "approve"); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, a.store.DecideApplicationTx(ctx, tx, guild, id, account, input.Decision)
	})
	return httpjson.NoContent(w, err)
}
