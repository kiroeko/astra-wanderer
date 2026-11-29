package tournaments

import (
	"net/http"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

type DirectoryInput struct {
	Filter tournaments.Filter
	httpapi.PageInput
}

func readTournamentDirectory(r *http.Request, operator bool) (DirectoryInput, error) {
	filters := []string{"mode", "starts_before", "ends_after"}
	if operator {
		filters = append(filters, "id", "name")
	}
	query, limit, err := httpjson.KeysetPageQuery(r, filters...)
	if err != nil {
		return DirectoryInput{}, err
	}
	filter := tournaments.Filter{ID: query.Get("id"), Name: strings.TrimSpace(query.Get("name")), Mode: query.Get("mode")}
	for key, destination := range map[string]*time.Time{"starts_before": &filter.StartsBefore, "ends_after": &filter.EndsAfter} {
		if raw := query.Get(key); raw != "" {
			parsed, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil || parsed.IsZero() {
				return DirectoryInput{}, httpjson.ErrInvalid
			}
			*destination = parsed
		}
	}
	return DirectoryInput{Filter: filter, PageInput: httpapi.PageInput{Cursor: query.Get("after"), Limit: limit}}, nil
}
