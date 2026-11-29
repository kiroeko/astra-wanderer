package guilds

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type OperatorGuildExport struct {
	FormatVersion int                   `json:"format_version"`
	Guild         guilds.OperatorGuild  `json:"guild"`
	Members       []guilds.RosterMember `json:"members"`
}

func (a endpoints) registerOperatorGuildReadRoutes() {
	const directory = "/v1/admin/guilds"
	const detail = directory + "/{guild}"
	a.operator("GET "+directory, "guilds.read", a.operatorGuildDirectoryHandler)
	a.operator("GET "+detail, "guilds.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		id := r.PathValue("guild")
		if !keys.Valid(id, 64) {
			return guilds.ErrInvalid
		}
		guild, err := a.commands.ReadOperator(r.Context(), id)
		return httpjson.OK(w, guild, err)
	})
	a.operator("GET "+detail+"/members", "guilds.read", a.operatorGuildRosterHandler)
	a.operator("GET "+detail+"/export", "guilds.export", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		id := r.PathValue("guild")
		if !keys.Valid(id, 64) {
			return guilds.ErrInvalid
		}
		roster, err := a.store.OperatorMembers(r.Context(), id, "", "", 0)
		return httpjson.OK(w, OperatorGuildExport{FormatVersion: 1, Guild: roster.Guild, Members: roster.Members}, err)
	})
	a.operator("GET /v1/admin/accounts/{account}/guild", "guilds.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		id := r.PathValue("account")
		if !keys.Valid(id, 64) {
			return guilds.ErrInvalid
		}
		membership, err := a.store.OperatorAccountGuild(r.Context(), id)
		return httpjson.OK(w, membership, err)
	})
}

func (a endpoints) operatorGuildDirectoryHandler(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
	query, limit, err := httpjson.KeysetPageQuery(r, "search")
	if err != nil {
		return err
	}
	search := strings.TrimSpace(query.Get("search"))
	if len(search) > 256 || !utf8.ValidString(search) || strings.ContainsRune(search, '\x00') {
		return guilds.ErrInvalid
	}
	after, err := parseKeysetCursor("guilds:"+search, query.Get("after"))
	if err != nil {
		return err
	}
	page, err := a.store.OperatorList(r.Context(), search, after, limit)
	return httpjson.OK(w, page, err)
}

func (a endpoints) operatorGuildRosterHandler(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
	id := r.PathValue("guild")
	if !keys.Valid(id, 64) {
		return guilds.ErrInvalid
	}
	query, limit, err := httpjson.KeysetPageQuery(r, "role")
	if err != nil {
		return err
	}
	role := query.Get("role")
	if !guilds.ValidRosterRole(role) {
		return guilds.ErrInvalid
	}
	after, err := parseKeysetCursor(guilds.RosterScope("guild-members:", id, role), query.Get("after"))
	if err != nil {
		return err
	}
	page, err := a.store.OperatorMembers(r.Context(), id, role, after, limit)
	return httpjson.OK(w, page, err)
}
