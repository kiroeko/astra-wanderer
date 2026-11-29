package scoreboards

import (
	"net/http"
	"strconv"

	app "github.com/kiroeko/astra-wanderer/server/platform/application/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	domain "github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type OperatorEndpoint func(http.ResponseWriter, *http.Request, identity.Identity) error
type ProtectOperator func(pattern, permission string, endpoint OperatorEndpoint) http.Handler

func RequireOperator(authorize func(*http.Request, string) (identity.Identity, error)) ProtectOperator {
	return func(_ string, permission string, endpoint OperatorEndpoint) http.Handler {
		return standalone(func(w http.ResponseWriter, r *http.Request) error {
			actor, err := authorize(r, permission)
			if err != nil {
				return err
			}
			return endpoint(w, r, actor)
		})
	}
}

type OperatorEntry struct {
	domain.Entry
	Revision string `json:"revision"`
}

type OperatorPage struct {
	Board   domain.Board    `json:"board"`
	Window  domain.Window   `json:"window"`
	Entries []OperatorEntry `json:"entries"`
	Next    string          `json:"next_cursor,omitempty"`
}

type entryVersion struct {
	WindowID   *uint64 `json:"window_id"`
	Revision   string  `json:"revision"`
	Reason     string  `json:"reason"`
	Historical bool    `json:"historical,omitempty"`
}

// RegisterOperatorScoreboardRoutes mounts reads and audited moderation on a
// mux. The host provides operator authentication for the named permission.
func RegisterOperatorScoreboardRoutes(mux *http.ServeMux, protect ProtectOperator, moderation app.Moderation) {
	register := func(pattern, permission string, handle OperatorEndpoint) {
		mux.Handle(pattern, protect(pattern, permission, handle))
	}
	const base = "/v1/admin/scoreboards"
	register("GET "+base, "rankings.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		limit, err := queryLimit(r, 32)
		if err != nil {
			return err
		}
		page, err := moderation.Directory(r.Context(), r.URL.Query().Get("after"), limit)
		return httpjson.OK(w, page, err)
	})
	register("GET "+base+"/{board}", "rankings.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		limit, err := queryLimit(r, 20)
		if err != nil {
			return err
		}
		window, err := queryWindow(r)
		if err != nil {
			return err
		}
		query := r.URL.Query()
		page, err := moderation.Entries(r.Context(), r.PathValue("board"), query.Get("participant_id"), window, query.Get("after"), limit)
		if err != nil {
			return err
		}
		entries := make([]OperatorEntry, len(page.Entries))
		for i, entry := range page.Entries {
			entries[i] = OperatorEntry{Entry: entry, Revision: strconv.FormatInt(entry.Revision, 10)}
		}
		return httpjson.OK(w, OperatorPage{Board: page.Board, Window: page.Window, Entries: entries, Next: page.Next}, nil)
	})
	register("GET "+base+"/{board}/windows", "rankings.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		limit, err := queryLimit(r, 20)
		if err != nil {
			return err
		}
		before, err := beforeWindow(r)
		if err != nil {
			return err
		}
		page, err := moderation.Windows(r.Context(), r.PathValue("board"), before, limit)
		return httpjson.OK(w, page, err)
	})
	register("POST "+base, "rankings.write", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		var input struct {
			domain.Definition
			Reason string `json:"reason"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		board, err := moderation.Create(r.Context(), actor, r.Header.Get("Idempotency-Key"), input.Reason, input.Definition)
		return httpjson.OK(w, board, err)
	})
	register("DELETE "+base+"/{id}", "rankings.delete", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		var input struct {
			Reason string `json:"reason"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		return noContent(w, moderation.Delete(r.Context(), actor, r.Header.Get("Idempotency-Key"), input.Reason, r.PathValue("id")))
	})
	register("PUT "+base+"/{id}/entries/{participant}", "rankings.write", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		var input struct {
			entryVersion
			Score     *int64 `json:"score"`
			Secondary *int64 `json:"secondary_score"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || input.Score == nil || input.Secondary == nil {
			return domain.ErrInvalid
		}
		return reviseEntry(w, r, moderation, actor, input.entryVersion, input.Score, input.Secondary)
	})
	register("DELETE "+base+"/{id}/entries/{participant}", "rankings.delete", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		var version entryVersion
		if err := httpjson.Read(w, r, &version); err != nil {
			return err
		}
		return reviseEntry(w, r, moderation, actor, version, nil, nil)
	})
}

func reviseEntry(w http.ResponseWriter, r *http.Request, moderation app.Moderation, actor identity.Identity,
	version entryVersion, score, secondary *int64) error {
	if version.WindowID == nil {
		return domain.ErrInvalid
	}
	change := app.EntryChange{ParticipantID: r.PathValue("participant"), WindowID: *version.WindowID, Revision: version.Revision,
		Historical: version.Historical, Score: score, Secondary: secondary}
	return noContent(w, moderation.ReviseEntry(r.Context(), actor, r.Header.Get("Idempotency-Key"), version.Reason, r.PathValue("id"), change))
}

func noContent(w http.ResponseWriter, err error) error {
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
