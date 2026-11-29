package backend

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

type operatorGuildExport struct {
	FormatVersion int                   `json:"format_version"`
	Guild         guilds.OperatorGuild  `json:"guild"`
	Members       []guilds.RosterMember `json:"members"`
}

func (a *API) registerOperatorGuildReadRoutes() {
	const directory = "/v1/admin/guilds"
	const detail = directory + "/{guild}"
	a.operator("GET "+directory, "guilds.read", a.operatorGuildDirectoryHandler)
	a.operator("GET "+detail, "guilds.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id := r.PathValue("guild")
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		guild, err := guilds.ReadOperator(r.Context(), a.store.db, id)
		return Respond(w, guild, err)
	})
	a.operator("GET "+detail+"/members", "guilds.read", a.operatorGuildRosterHandler)
	a.operator("GET "+detail+"/export", "guilds.export", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id := r.PathValue("guild")
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		roster, err := a.store.Guilds.OperatorMembers(r.Context(), id, "", "", 0)
		return Respond(w, operatorGuildExport{FormatVersion: 1, Guild: roster.Guild, Members: roster.Members}, err)
	})
	a.operator("GET /v1/admin/accounts/{account}/guild", "guilds.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id := r.PathValue("account")
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		membership, err := a.store.Guilds.OperatorAccountGuild(r.Context(), id)
		return Respond(w, membership, err)
	})
}

func (a *API) operatorGuildDirectoryHandler(w http.ResponseWriter, r *http.Request, _ Identity) error {
	query, limit, err := keysetPageQuery(r, "search")
	if err != nil {
		return err
	}
	search := strings.TrimSpace(query.Get("search"))
	if len(search) > 256 || !utf8.ValidString(search) || strings.ContainsRune(search, '\x00') {
		return ErrInvalid
	}
	after, err := parseKeysetCursor("guilds:"+search, query.Get("after"))
	if err != nil {
		return err
	}
	page, err := a.store.Guilds.OperatorList(r.Context(), search, after, limit)
	return Respond(w, page, err)
}

func (a *API) operatorGuildRosterHandler(w http.ResponseWriter, r *http.Request, _ Identity) error {
	id := r.PathValue("guild")
	if !ValidKey(id, 64) {
		return ErrInvalid
	}
	query, limit, err := keysetPageQuery(r, "role")
	if err != nil {
		return err
	}
	role := query.Get("role")
	if !guilds.ValidRosterRole(role) {
		return ErrInvalid
	}
	after, err := parseKeysetCursor(guilds.RosterScope("guild-members:", id, role), query.Get("after"))
	if err != nil {
		return err
	}
	page, err := a.store.Guilds.OperatorMembers(r.Context(), id, role, after, limit)
	return Respond(w, page, err)
}
