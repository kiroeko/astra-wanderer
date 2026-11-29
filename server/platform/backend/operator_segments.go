package backend

import (
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

func (a *API) registerOperatorSegments() {
	const base = "/v1/admin/segments"
	a.operator("GET "+base, "segments.read", a.operatorSegmentCatalog)
	a.operator("GET /v1/admin/config-segments", "configs.read", a.operatorSegmentCatalog)
	a.operator("GET "+base+"/{id}/count", "segments.read", a.operatorSegmentCount)
	a.operatorSession("GET "+base+"/{id}/members", a.operatorSegmentMembers)
}

func (a *API) operatorSegmentCatalog(w http.ResponseWriter, r *http.Request, _ Identity) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	return Respond(w, struct {
		Segments []configs.SegmentInfo `json:"segments"`
	}{a.store.Configs.ListSegments()}, nil)
}

func (a *API) operatorSegmentCount(w http.ResponseWriter, r *http.Request, _ Identity) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	count, err := a.store.Configs.SegmentCount(r.Context(), r.PathValue("id"))
	return Respond(w, count, err)
}

func (a *API) operatorSegmentMembers(w http.ResponseWriter, r *http.Request, actor Identity) error {
	ctx := r.Context()
	access, err := staff.ResolveAccess(ctx, a.store.db, actor)
	if err != nil {
		return err
	}
	if !slices.Contains(access.Permissions, "segments.read") || !slices.Contains(access.Permissions, "accounts.read") {
		return ErrForbidden
	}
	query, limit, err := keysetPageQuery(r)
	if err != nil {
		return err
	}
	page, err := a.store.Configs.SegmentMembers(ctx, r.PathValue("id"), query.Get("after"), limit)
	return Respond(w, page, err)
}
