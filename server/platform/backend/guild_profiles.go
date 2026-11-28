package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var guildLanguageTag = regexp.MustCompile(`^[A-Za-z]{1,8}(-[A-Za-z0-9]{1,8})*$`)

func validGuildLanguage(language string) bool {
	return language == "" || len(language) <= 35 && guildLanguageTag.MatchString(language)
}

type guildProfileFields struct {
	Name        *string `json:"name,omitempty"`
	Open        *bool   `json:"open,omitempty"`
	Description *string `json:"description,omitempty"`
	Language    *string `json:"language,omitempty"`
	AvatarURL   *string `json:"avatar_url,omitempty"`
}

func (p guildProfileFields) empty() bool {
	return p.Name == nil && p.Open == nil && p.Description == nil && p.Language == nil && p.AvatarURL == nil
}

func (p *guildProfileFields) validate() error {
	if p.Name != nil {
		*p.Name = strings.TrimSpace(*p.Name)
		if !validName(*p.Name) {
			return ErrInvalid
		}
	}
	if p.Description != nil && (!utf8.ValidString(*p.Description) || utf8.RuneCountInString(*p.Description) > 512 ||
		strings.ContainsRune(*p.Description, '\x00')) {
		return ErrInvalid
	}
	if p.Language != nil && !validGuildLanguage(*p.Language) {
		return ErrInvalid
	}
	if p.AvatarURL != nil && *p.AvatarURL != "" {
		parsed, err := url.Parse(*p.AvatarURL)
		if err != nil || len(*p.AvatarURL) > 2048 || parsed.Hostname() == "" || parsed.User != nil ||
			(parsed.Scheme != "https" && parsed.Scheme != "http") {
			return ErrInvalid
		}
	}
	return nil
}

func (a *API) patchGuildProfile(w http.ResponseWriter, r *http.Request, user Identity) error {
	var input struct {
		guildProfileFields
		Revision string `json:"revision"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	guild := r.PathValue("guild")
	revision, err := strconv.ParseInt(input.Revision, 10, 64)
	if !ValidKey(guild, 64) || err != nil || revision < 1 || strconv.FormatInt(revision, 10) != input.Revision || input.empty() {
		return ErrInvalid
	}
	if err := input.validate(); err != nil {
		return err
	}
	operation := GuildProfileHookInput{GuildTargetHookInput{guild}, input.guildProfileFields}
	result, err := runGameREST(a, r, user, "guilds.update", operation,
		func(ctx context.Context, projected GuildProfileHookInput) (Guild, error) {
			if projected.GuildID != guild || projected.empty() || projected.validate() != nil {
				return Guild{}, ErrInvalid
			}
			return a.store.updateGuildProfile(ctx, guild, user.ID, input.Revision, projected.GuildProfileFields)
		})
	return Respond(w, result, err)
}

func (s *Store) updateGuildProfile(ctx context.Context, id, account, revision string, fields guildProfileFields) (Guild, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (Guild, error) {
		if err := lockAccounts(ctx, tx, account); err != nil {
			return Guild{}, err
		}
		var current string
		err := tx.QueryRowContext(ctx, `SELECT revision::text FROM guilds WHERE id = $1 FOR UPDATE`, id).Scan(&current)
		if IsMissing(err) {
			return Guild{}, ErrNotFound
		}
		if err != nil {
			return Guild{}, err
		}
		// Membership writers lock the guild, so this role cannot change before commit.
		role, err := guildRole(ctx, tx, id, account)
		if err != nil {
			return Guild{}, err
		}
		if role != "owner" && role != "officer" {
			return Guild{}, ErrForbidden
		}
		if current != revision {
			return Guild{}, ErrConflict
		}
		if err := applyGuildProfile(ctx, tx, id, fields, nil, nil); err != nil {
			return Guild{}, err
		}
		return scanGuild(tx.QueryRowContext(ctx, guildView+` WHERE g.id = $1`, id))
	})
}

func applyGuildProfile(ctx context.Context, tx *sql.Tx, guild string, patch guildProfileFields, metadata json.RawMessage, maxMembers *int) error {
	if maxMembers != nil {
		var size int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM guild_members WHERE guild_id = $1`, guild).Scan(&size); err != nil {
			return err
		}
		if *maxMembers < size {
			return ErrConflict
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE guilds SET name = COALESCE($2, name), open_join = COALESCE($3, open_join),
		description = COALESCE($4, description), language = COALESCE($5, language),
		avatar_url = COALESCE($6, avatar_url), metadata = COALESCE($7::jsonb, metadata),
		max_members = COALESCE($8, max_members), revision = revision + 1 WHERE id = $1`,
		guild, patch.Name, patch.Open, patch.Description, patch.Language, patch.AvatarURL, metadata, maxMembers)
	switch SQLState(err) {
	case "22P02", "22P05", "22003":
		return ErrInvalid
	}
	return DuplicateRecord(err)
}
