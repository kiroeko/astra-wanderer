package backend

import (
	"context"
	"net/http"
	"strings"
	"unicode/utf8"
)

type auditActor struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

type auditActorPage struct {
	Actors []auditActor `json:"actors"`
	Next   string       `json:"next,omitempty"`
}

func (a *API) listAuditActors(w http.ResponseWriter, r *http.Request, _ Identity) error {
	query, limit, err := keysetPageQuery(r, "search")
	if err != nil {
		return err
	}
	search := strings.TrimSpace(query.Get("search"))
	if len(search) > 256 || !utf8.ValidString(search) || strings.ContainsRune(search, '\x00') {
		return ErrInvalid
	}
	scope := "audit-actors:" + search
	after, err := parseKeysetCursor(scope, query.Get("after"))
	if err != nil {
		return err
	}
	page, err := a.store.readAuditActors(r.Context(), search, after, scope, limit)
	return Respond(w, page, err)
}

func (s *Store) readAuditActors(ctx context.Context, search, after, scope string, limit int) (auditActorPage, error) {
	// History is authoritative for membership. An operator can change names,
	// leave the staff or lose the account while the audit references remain.
	rows, err := s.db.QueryContext(ctx, `SELECT history.actor_id, COALESCE(a.display_name, '')
		FROM (SELECT DISTINCT actor_id FROM audit_log WHERE actor_id > $1) history
		LEFT JOIN accounts a ON a.id = history.actor_id
		WHERE $2::text = '' OR strpos(lower(history.actor_id), lower($2 COLLATE "C")) > 0
			OR strpos(lower(a.display_name COLLATE "und-x-icu"), lower($2 COLLATE "und-x-icu")) > 0
		ORDER BY history.actor_id LIMIT $3`, after, search, limit+1)
	if err != nil {
		return auditActorPage{}, err
	}
	defer rows.Close()
	page := auditActorPage{Actors: make([]auditActor, 0, limit)}
	for rows.Next() {
		if len(page.Actors) == limit {
			page.Next = keysetCursor(scope, page.Actors[limit-1].ID)
			break
		}
		var actor auditActor
		if err := rows.Scan(&actor.ID, &actor.DisplayName); err != nil {
			return auditActorPage{}, err
		}
		page.Actors = append(page.Actors, actor)
	}
	return page, rows.Err()
}
