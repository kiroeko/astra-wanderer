package tournaments

import (
	"errors"
	"net/http"

	app "github.com/kiroeko/astra-wanderer/server/platform/application/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/rankings"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func RegisterOperator(operator httpapi.Operator, useCases *app.Administration, acceptMode func(string, tournaments.ScoringKind) bool) error {
	if operator == nil || useCases == nil || acceptMode == nil {
		return errors.New("tournament operations require operator authorization, tournament management and a scoring policy")
	}

	operator("GET /v1/admin/tournaments/series", "tournaments.read", seriesList(useCases.Reads))
	operator("GET /v1/admin/tournaments/series/{key}/instances", "tournaments.read", seriesInstances(useCases.Reads))
	operator("GET /v1/admin/tournaments", "tournaments.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		input, err := readTournamentDirectory(r, true)
		if err != nil {
			return err
		}
		page, err := useCases.Reads.List(r.Context(), input.Filter, input.Cursor, input.Limit)
		return httpjson.OK(w, page, err)
	})
	operator("GET /v1/admin/tournaments/{id}", "tournaments.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		id := r.PathValue("id")
		if !keys.Valid(id, 64) || r.URL.RawQuery != "" {
			return httpjson.ErrInvalid
		}
		result, err := useCases.Reads.Get(r.Context(), id)
		return httpjson.OK(w, result, err)
	})
	operator("POST /v1/admin/tournaments/{id}/attempts", "tournaments.write", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		var input app.GrantAttemptsInput
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		allowance, err := useCases.GrantAttempts(r.Context(), actor.ID, r.PathValue("id"), input)
		return httpjson.OK(w, allowance, err)
	})
	operator("POST /v1/admin/tournaments", "tournaments.write", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input tournaments.Schedule
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		if !acceptMode(input.Mode, input.Scoring) {
			return httpjson.ErrInvalid
		}
		created, err := useCases.Create(r.Context(), user.ID, input)
		return httpjson.OK(w, created, err)
	})
	operator("POST /v1/admin/tournaments/series", "tournaments.write", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var definition tournaments.SeriesDefinition
		if err := httpjson.Read(w, r, &definition); err != nil {
			return err
		}
		if !acceptMode(definition.Mode, definition.Scoring) {
			return httpjson.ErrInvalid
		}
		created, err := useCases.CreateSeries(r.Context(), user.ID, definition)
		return httpjson.OK(w, created, err)
	})
	operator("POST /v1/admin/tournaments/{id}/cancel", "tournaments.write", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		tournament := r.PathValue("id")
		if !keys.Valid(tournament, 64) {
			return httpjson.ErrInvalid
		}
		var input struct {
			Reason string `json:"reason"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		receipt, err := useCases.Cancel(r.Context(), actor, r.Header.Get("Idempotency-Key"), tournament, input.Reason)
		return httpjson.OK(w, receipt, err)
	})
	const ranks = "/v1/admin/tournaments/{id}/rankings"
	operator("GET "+ranks, "rankings.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		limit, err := rankings.Limit(r, 50)
		if err != nil {
			return err
		}
		query := r.URL.Query()
		page, err := useCases.Reads.OperatorRanks(r.Context(), r.PathValue("id"), query.Get("character_id"), query.Get("after"), limit)
		return httpjson.OK(w, page, err)
	})
	operator("PUT "+ranks+"/{character}", "rankings.write", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		var input struct {
			app.RankChange
			tournaments.RankCorrection
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		return httpjson.NoContent(w, useCases.ChangeRank(r.Context(), actor, r.Header.Get("Idempotency-Key"),
			r.PathValue("id"), r.PathValue("character"), input.RankChange, &input.RankCorrection))
	})
	operator("DELETE "+ranks+"/{character}", "rankings.delete", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		var input app.RankChange
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		return httpjson.NoContent(w, useCases.ChangeRank(r.Context(), actor, r.Header.Get("Idempotency-Key"),
			r.PathValue("id"), r.PathValue("character"), input, nil))
	})
	return nil
}
