package guilds

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

var guildLanguageTag = regexp.MustCompile(`^[A-Za-z]{1,8}(-[A-Za-z0-9]{1,8})*$`)

func ValidLanguage(language string) bool {
	return language == "" || len(language) <= 35 && guildLanguageTag.MatchString(language)
}

type ProfileFields struct {
	Name        *string `json:"name,omitempty"`
	Open        *bool   `json:"open,omitempty"`
	Description *string `json:"description,omitempty"`
	Language    *string `json:"language,omitempty"`
	AvatarURL   *string `json:"avatar_url,omitempty"`
}

func (p ProfileFields) Empty() bool {
	return p.Name == nil && p.Open == nil && p.Description == nil && p.Language == nil && p.AvatarURL == nil
}

func (p *ProfileFields) Validate() error {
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
	if p.Language != nil && !ValidLanguage(*p.Language) {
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

func (s Repository) UpdateProfile(ctx context.Context, id, account, revision string, fields ProfileFields) (Guild, error) {
	if fields.Empty() {
		return Guild{}, ErrInvalid
	}
	if err := fields.Validate(); err != nil {
		return Guild{}, err
	}
	return inTx(ctx, s, func(tx *sql.Tx) (Guild, error) {
		if err := lockAccounts(ctx, tx, account); err != nil {
			return Guild{}, err
		}
		var current string
		err := tx.QueryRowContext(ctx, `SELECT revision::text FROM guilds WHERE id = $1 FOR UPDATE`, id).Scan(&current)
		if isMissing(err) {
			return Guild{}, ErrNotFound
		}
		if err != nil {
			return Guild{}, err
		}
		// Membership writers lock the guild, so this role cannot change before commit.
		role, err := Role(ctx, tx, id, account)
		if err != nil {
			return Guild{}, err
		}
		if role != "owner" && role != "officer" {
			return Guild{}, ErrForbidden
		}
		if current != revision {
			return Guild{}, ErrConflict
		}
		if err := ApplyProfileTx(ctx, tx, id, fields, nil, nil); err != nil {
			return Guild{}, err
		}
		return scanGuild(tx.QueryRowContext(ctx, guildView+` WHERE g.id = $1`, id))
	})
}

func ApplyProfileTx(ctx context.Context, tx *sql.Tx, guild string, patch ProfileFields, metadata json.RawMessage, maxMembers *int) error {
	if maxMembers != nil {
		if *maxMembers < 1 || *maxMembers > MaxMembers {
			return ErrInvalid
		}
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
	switch sqlState(err) {
	case "22P02", "22P05", "22003":
		return ErrInvalid
	}
	return duplicateRecord(err)
}

type OperatorProfilePatch struct {
	ProfileFields
	Metadata   json.RawMessage `json:"metadata,omitempty"`
	MaxMembers *int            `json:"max_members,omitempty"`
}

func (p *OperatorProfilePatch) Validate() error {
	if p.ProfileFields.Empty() && p.Metadata == nil && p.MaxMembers == nil {
		return ErrInvalid
	}
	if err := p.ProfileFields.Validate(); err != nil {
		return err
	}
	if p.Metadata != nil {
		var metadata map[string]any
		decoder := json.NewDecoder(bytes.NewReader(p.Metadata))
		decoder.UseNumber()
		if len(p.Metadata) > 4096 || decoder.Decode(&metadata) != nil || metadata == nil {
			return ErrInvalid
		}
		normalized, err := json.Marshal(metadata)
		if err != nil || len(normalized) > 4096 {
			return ErrInvalid
		}
		p.Metadata = normalized
	}
	if p.MaxMembers != nil && (*p.MaxMembers < 1 || *p.MaxMembers > MaxMembers) {
		return ErrInvalid
	}
	return nil
}
