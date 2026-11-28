package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type operatorGuild struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Owner       string          `json:"owner_id"`
	Open        bool            `json:"open"`
	Size        int             `json:"size"`
	Description string          `json:"description"`
	Language    string          `json:"language"`
	AvatarURL   string          `json:"avatar_url"`
	Metadata    json.RawMessage `json:"metadata"`
	MaxMembers  int             `json:"max_members"`
	Revision    string          `json:"revision"`
	CreatedAt   time.Time       `json:"created_at"`
}

type operatorGuildMember struct {
	Account  string    `json:"account_id"`
	Name     string    `json:"display_name"`
	Role     string    `json:"role"`
	JoinedAt time.Time `json:"joined_at"`
}

type operatorGuildDirectory struct {
	Guilds     []operatorGuild `json:"guilds"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

type operatorGuildMembers struct {
	Guild      operatorGuild         `json:"guild"`
	Members    []operatorGuildMember `json:"members"`
	NextCursor string                `json:"next_cursor,omitempty"`
}

type operatorGuildExport struct {
	FormatVersion int                   `json:"format_version"`
	Guild         operatorGuild         `json:"guild"`
	Members       []operatorGuildMember `json:"members"`
}

type operatorAccountGuild struct {
	Guild  *operatorGuild       `json:"guild"`
	Member *operatorGuildMember `json:"member"`
}

const operatorGuildView = `SELECT g.id, g.name, g.owner_id, g.open_join,
	(SELECT COUNT(*) FROM guild_members m WHERE m.guild_id = g.id),
	g.description, g.language, g.avatar_url, g.metadata, g.max_members, g.revision::text, g.created_at FROM guilds g`

func scanOperatorGuild(row rowScanner) (operatorGuild, error) {
	var guild operatorGuild
	err := row.Scan(&guild.ID, &guild.Name, &guild.Owner, &guild.Open, &guild.Size, &guild.Description,
		&guild.Language, &guild.AvatarURL, &guild.Metadata, &guild.MaxMembers, &guild.Revision, &guild.CreatedAt)
	if IsMissing(err) {
		return operatorGuild{}, ErrNotFound
	}
	return guild, err
}

func operatorGuildCursor(scope, id string) string {
	key := sha256.Sum256([]byte(scope))
	return base64.RawURLEncoding.EncodeToString(append(key[:], id...))
}

func parseOperatorGuildCursor(scope, cursor string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	codec := base64.RawURLEncoding.Strict()
	if len(cursor) > codec.EncodedLen(sha256.Size+64) {
		return "", ErrInvalid
	}
	data, err := codec.DecodeString(cursor)
	if err != nil || len(data) <= sha256.Size || codec.EncodeToString(data) != cursor {
		return "", ErrInvalid
	}
	key := sha256.Sum256([]byte(scope))
	id := string(data[sha256.Size:])
	if !bytes.Equal(data[:sha256.Size], key[:]) || !ValidKey(id, 64) {
		return "", ErrInvalid
	}
	return id, nil
}

func operatorGuildPageQuery(r *http.Request, allowSearch bool) (url.Values, int, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, 0, ErrInvalid
	}
	for key, values := range query {
		if len(values) != 1 || key != "after" && key != "limit" && !(allowSearch && key == "search") {
			return nil, 0, ErrInvalid
		}
	}
	limit := 32
	if query.Has("limit") {
		raw := query.Get("limit")
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 || strconv.Itoa(limit) != raw {
			return nil, 0, ErrInvalid
		}
	}
	return query, limit, nil
}

func (s *Store) listOperatorGuilds(ctx context.Context, search, after string, limit int) (operatorGuildDirectory, error) {
	rows, err := s.db.QueryContext(ctx, operatorGuildView+` WHERE g.id > $1 AND ($2::text = '' OR g.id = $2
		OR strpos(lower(g.name COLLATE "und-x-icu"), lower($2 COLLATE "und-x-icu")) > 0)
		ORDER BY g.id LIMIT $3`, after, search, limit+1)
	if err != nil {
		return operatorGuildDirectory{}, err
	}
	defer rows.Close()
	page := operatorGuildDirectory{Guilds: make([]operatorGuild, 0, limit)}
	for rows.Next() {
		if len(page.Guilds) == limit {
			page.NextCursor = operatorGuildCursor("guilds:"+search, page.Guilds[limit-1].ID)
			break
		}
		guild, err := scanOperatorGuild(rows)
		if err != nil {
			return operatorGuildDirectory{}, err
		}
		page.Guilds = append(page.Guilds, guild)
	}
	return page, rows.Err()
}

func readOperatorGuild(ctx context.Context, db rowQuery, id string) (operatorGuild, error) {
	return scanOperatorGuild(db.QueryRowContext(ctx, operatorGuildView+` WHERE g.id = $1`, id))
}

func readOperatorGuildMembers(ctx context.Context, tx *sql.Tx, guild, after string, limit int) ([]operatorGuildMember, error) {
	rows, err := tx.QueryContext(ctx, `SELECT m.account_id, a.display_name, m.member_role, m.joined_at
		FROM guild_members m JOIN accounts a ON a.id = m.account_id
		WHERE m.guild_id = $1 AND m.account_id > $2 ORDER BY m.account_id LIMIT $3`, guild, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := make([]operatorGuildMember, 0, limit)
	for rows.Next() {
		var member operatorGuildMember
		if err := rows.Scan(&member.Account, &member.Name, &member.Role, &member.JoinedAt); err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, rows.Err()
}

func (s *Store) operatorGuildRoster(ctx context.Context, id, after string, limit int) (operatorGuildMembers, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return operatorGuildMembers{}, err
	}
	defer tx.Rollback()
	guild, err := readOperatorGuild(ctx, tx, id)
	if err != nil {
		return operatorGuildMembers{}, err
	}
	fetch := limit + 1
	if limit == 0 {
		// Export uses the complete roster from the same snapshot as the summary.
		fetch = guild.Size
	}
	members, err := readOperatorGuildMembers(ctx, tx, id, after, fetch)
	if err != nil {
		return operatorGuildMembers{}, err
	}
	page := operatorGuildMembers{Guild: guild, Members: members}
	if limit > 0 && len(members) > limit {
		page.NextCursor = operatorGuildCursor("guild-members:"+id, members[limit-1].Account)
		page.Members = members[:limit]
	}
	return page, tx.Commit()
}

func (s *Store) findOperatorAccountGuild(ctx context.Context, account string) (operatorAccountGuild, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return operatorAccountGuild{}, err
	}
	defer tx.Rollback()
	var member operatorGuildMember
	var guildID, role sql.NullString
	var joinedAt sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT a.id, a.display_name, m.guild_id, m.member_role, m.joined_at
		FROM accounts a LEFT JOIN guild_members m ON m.account_id = a.id WHERE a.id = $1`, account).
		Scan(&member.Account, &member.Name, &guildID, &role, &joinedAt)
	if IsMissing(err) {
		return operatorAccountGuild{}, ErrNotFound
	}
	if err != nil {
		return operatorAccountGuild{}, err
	}
	if !guildID.Valid {
		return operatorAccountGuild{}, tx.Commit()
	}
	guild, err := readOperatorGuild(ctx, tx, guildID.String)
	if err != nil {
		return operatorAccountGuild{}, err
	}
	member.Role, member.JoinedAt = role.String, joinedAt.Time
	return operatorAccountGuild{Guild: &guild, Member: &member}, tx.Commit()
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
		guild, err := readOperatorGuild(r.Context(), a.store.db, id)
		return Respond(w, guild, err)
	})
	a.operator("GET "+detail+"/members", "guilds.read", a.operatorGuildRosterHandler)
	a.operator("GET "+detail+"/export", "guilds.export", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id := r.PathValue("guild")
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		roster, err := a.store.operatorGuildRoster(r.Context(), id, "", 0)
		return Respond(w, operatorGuildExport{FormatVersion: 1, Guild: roster.Guild, Members: roster.Members}, err)
	})
	a.operator("GET /v1/admin/accounts/{account}/guild", "guilds.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id := r.PathValue("account")
		if !ValidKey(id, 64) {
			return ErrInvalid
		}
		membership, err := a.store.findOperatorAccountGuild(r.Context(), id)
		return Respond(w, membership, err)
	})
}

func (a *API) operatorGuildDirectoryHandler(w http.ResponseWriter, r *http.Request, _ Identity) error {
	query, limit, err := operatorGuildPageQuery(r, true)
	if err != nil {
		return err
	}
	search := strings.TrimSpace(query.Get("search"))
	if len(search) > 256 || !utf8.ValidString(search) || strings.ContainsRune(search, '\x00') {
		return ErrInvalid
	}
	after, err := parseOperatorGuildCursor("guilds:"+search, query.Get("after"))
	if err != nil {
		return err
	}
	page, err := a.store.listOperatorGuilds(r.Context(), search, after, limit)
	return Respond(w, page, err)
}

func (a *API) operatorGuildRosterHandler(w http.ResponseWriter, r *http.Request, _ Identity) error {
	id := r.PathValue("guild")
	if !ValidKey(id, 64) {
		return ErrInvalid
	}
	query, limit, err := operatorGuildPageQuery(r, false)
	if err != nil {
		return err
	}
	after, err := parseOperatorGuildCursor("guild-members:"+id, query.Get("after"))
	if err != nil {
		return err
	}
	page, err := a.store.operatorGuildRoster(r.Context(), id, after, limit)
	return Respond(w, page, err)
}
