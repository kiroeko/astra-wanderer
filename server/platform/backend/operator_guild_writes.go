package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	operatorGuildWrite  = "guilds.write"
	operatorGuildDelete = "guilds.delete"
)

var operatorGuildLanguage = regexp.MustCompile(`^[A-Za-z]{1,8}(-[A-Za-z0-9]{1,8})*$`)

type operatorGuildCommand struct {
	Revision string `json:"revision"`
	Reason   string `json:"reason"`
}

type operatorGuildProfilePatch struct {
	Name        *string         `json:"name,omitempty"`
	Open        *bool           `json:"open,omitempty"`
	Description *string         `json:"description,omitempty"`
	Language    *string         `json:"language,omitempty"`
	AvatarURL   *string         `json:"avatar_url,omitempty"`
	Metadata    json.RawMessage `json:"metadata,omitempty"`
	MaxMembers  *int            `json:"max_members,omitempty"`
}

type operatorGuildAddReceipt struct {
	Added    int64  `json:"added"`
	Revision string `json:"revision"`
}

type operatorGuildState struct {
	name       string
	owner      string
	maxMembers int
	revision   int64
}

func (a *API) registerOperatorGuildWriteRoutes() {
	const path = "/v1/admin/guilds/{guild}"
	a.operator("PATCH "+path, operatorGuildWrite, a.patchOperatorGuildProfile)
	a.operator("POST "+path+"/members", operatorGuildWrite, a.addOperatorGuildMembers)
	a.operator("PATCH "+path+"/members/{account}", operatorGuildWrite, a.patchOperatorGuildMember)
	a.operator("DELETE "+path+"/members/{account}", operatorGuildWrite, a.removeOperatorGuildMember)
	a.operator("POST "+path+"/owner", operatorGuildWrite, a.transferOperatorGuildOwner)
	a.operator("DELETE "+path, operatorGuildDelete, a.disbandOperatorGuild)
}

func recordOperatorGuildChange[T any](a *API, r *http.Request, actor Identity, permission, action string,
	command operatorGuildCommand, input any, accounts []string,
	change func(*sql.Tx, string, operatorGuildState) (T, error)) (T, error) {
	var empty T
	guild := r.PathValue("guild")
	revision, err := strconv.ParseInt(command.Revision, 10, 64)
	if !ValidKey(guild, 64) || err != nil || revision < 1 || strconv.FormatInt(revision, 10) != command.Revision {
		return empty, ErrInvalid
	}
	auditInput := struct {
		Revision string `json:"revision"`
		Fields   any    `json:"fields,omitempty"`
	}{command.Revision, input}
	// Reserve the actor in this same order. The audit row also references
	// that account, so it must not first acquire an account lock after the guild.
	lockedAccounts := slices.Concat(accounts, []string{actor.ID})
	slices.Sort(lockedAccounts)
	lockedAccounts = slices.Compact(lockedAccounts)
	ctx := r.Context()
	return recordOperatorChange(ctx, a.store, actor, permission, r.Header.Get("Idempotency-Key"), action, guild, command.Reason,
		auditInput, func(tx *sql.Tx) (T, error) {
			if err := lockOperatorGuildAccounts(ctx, tx, lockedAccounts); err != nil {
				return empty, err
			}
			if err := requireOperatorPermissions(ctx, tx, actor, permission); err != nil {
				return empty, err
			}
			state, err := lockOperatorGuildState(ctx, tx, guild, revision)
			if err != nil {
				return empty, err
			}
			return change(tx, guild, state)
		})
}

// Player joins and invites lock accounts before the guild. Membership and
// ownership changes keep the same lock order.
func lockOperatorGuildAccounts(ctx context.Context, tx *sql.Tx, accounts []string) error {
	rows, err := tx.QueryContext(ctx, `SELECT (banned_until IS NULL OR banned_until <= statement_timestamp())
		FROM accounts WHERE id = ANY($1::varchar[]) ORDER BY id FOR NO KEY UPDATE`, accounts)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var allowed bool
		if err := rows.Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return ErrForbidden
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != len(accounts) {
		return ErrNotFound
	}
	return nil
}

func lockOperatorGuildState(ctx context.Context, tx *sql.Tx, guild string, revision int64) (operatorGuildState, error) {
	var state operatorGuildState
	err := tx.QueryRowContext(ctx, `SELECT name, owner_id, max_members, revision FROM guilds WHERE id = $1 FOR UPDATE`, guild).
		Scan(&state.name, &state.owner, &state.maxMembers, &state.revision)
	if IsMissing(err) {
		return state, ErrNotFound
	}
	if err == nil && state.revision != revision {
		return state, ErrConflict
	}
	return state, err
}

func (p *operatorGuildProfilePatch) validate() error {
	if p.Name == nil && p.Open == nil && p.Description == nil && p.Language == nil && p.AvatarURL == nil && p.Metadata == nil && p.MaxMembers == nil {
		return ErrInvalid
	}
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
	if p.Language != nil && *p.Language != "" && (len(*p.Language) > 35 || !operatorGuildLanguage.MatchString(*p.Language)) {
		return ErrInvalid
	}
	if p.AvatarURL != nil && *p.AvatarURL != "" {
		parsed, err := url.Parse(*p.AvatarURL)
		if err != nil || len(*p.AvatarURL) > 2048 || parsed.Hostname() == "" || parsed.User != nil ||
			(parsed.Scheme != "https" && parsed.Scheme != "http") {
			return ErrInvalid
		}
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
	if p.MaxMembers != nil && (*p.MaxMembers < 1 || *p.MaxMembers > maxGuildMembers) {
		return ErrInvalid
	}
	return nil
}

func (a *API) patchOperatorGuildProfile(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		operatorGuildCommand
		operatorGuildProfilePatch
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	patch := input.operatorGuildProfilePatch
	if err := patch.validate(); err != nil {
		return err
	}
	// Metadata is opaque game data. Retain its fingerprint in the audit trail.
	audit := struct {
		operatorGuildProfilePatch
		MetadataDigest string `json:"metadata_sha256,omitempty"`
	}{operatorGuildProfilePatch: patch}
	if patch.Metadata != nil {
		digest := sha256.Sum256(patch.Metadata)
		audit.Metadata, audit.MetadataDigest = nil, hex.EncodeToString(digest[:])
	}
	ctx := r.Context()
	_, err := recordOperatorGuildChange(a, r, actor, operatorGuildWrite, "update_guild", input.operatorGuildCommand, audit, nil,
		func(tx *sql.Tx, guild string, _ operatorGuildState) (struct{}, error) {
			return struct{}{}, applyOperatorGuildProfile(ctx, tx, guild, patch)
		})
	return emptyResponse(w, err)
}

func applyOperatorGuildProfile(ctx context.Context, tx *sql.Tx, guild string, patch operatorGuildProfilePatch) error {
	if patch.MaxMembers != nil {
		var size int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM guild_members WHERE guild_id = $1`, guild).Scan(&size); err != nil {
			return err
		}
		if *patch.MaxMembers < size {
			return ErrConflict
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE guilds SET name = COALESCE($2, name), open_join = COALESCE($3, open_join),
		description = COALESCE($4, description), language = COALESCE($5, language),
		avatar_url = COALESCE($6, avatar_url), metadata = COALESCE($7::jsonb, metadata),
		max_members = COALESCE($8, max_members), revision = revision + 1 WHERE id = $1`,
		guild, patch.Name, patch.Open, patch.Description, patch.Language, patch.AvatarURL, patch.Metadata, patch.MaxMembers)
	switch SQLState(err) {
	case "22P02", "22P05", "22003":
		return ErrInvalid
	}
	return DuplicateRecord(err)
}

func (a *API) addOperatorGuildMembers(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		operatorGuildCommand
		Accounts []string `json:"accounts"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if len(input.Accounts) < 1 || len(input.Accounts) > maxGuildMembers {
		return ErrInvalid
	}
	for _, account := range input.Accounts {
		if !ValidKey(account, 64) {
			return ErrInvalid
		}
	}
	slices.Sort(input.Accounts)
	accounts := slices.Compact(input.Accounts)
	ctx := r.Context()
	receipt, err := recordOperatorGuildChange(a, r, actor, operatorGuildWrite, "add_guild_members", input.operatorGuildCommand,
		struct {
			Accounts []string `json:"accounts"`
		}{accounts}, accounts, func(tx *sql.Tx, guild string, state operatorGuildState) (operatorGuildAddReceipt, error) {
			return applyOperatorGuildAddMembers(ctx, tx, guild, state, accounts)
		})
	return Respond(w, receipt, err)
}

func applyOperatorGuildAddMembers(ctx context.Context, tx *sql.Tx, guild string, state operatorGuildState,
	accounts []string) (operatorGuildAddReceipt, error) {
	var empty operatorGuildAddReceipt
	var size, existing int
	var elsewhere, guildBanned bool
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM guild_members WHERE guild_id = $1),
		COUNT(*) FILTER (WHERE guild_id = $1), COALESCE(BOOL_OR(guild_id <> $1), FALSE),
		EXISTS (SELECT 1 FROM guild_bans WHERE guild_id = $1 AND account_id = ANY($2::varchar[])
			AND (expires_at IS NULL OR expires_at > statement_timestamp()))
		FROM guild_members WHERE account_id = ANY($2::varchar[])`, guild, accounts).Scan(&size, &existing, &elsewhere, &guildBanned); err != nil {
		return empty, err
	}
	if guildBanned {
		return empty, ErrForbidden
	}
	if elsewhere || size+len(accounts)-existing > state.maxMembers {
		return empty, ErrConflict
	}
	rows, err := tx.QueryContext(ctx, `INSERT INTO guild_members (guild_id, account_id, member_role)
		SELECT $1, requested.id, 'member' FROM unnest($2::varchar[]) AS requested(id)
		WHERE NOT EXISTS (SELECT 1 FROM guild_members WHERE account_id = requested.id)
		RETURNING account_id`, guild, accounts)
	if err != nil {
		return empty, DuplicateRecord(err)
	}
	defer rows.Close()
	var added []string
	for rows.Next() {
		var account string
		if err := rows.Scan(&account); err != nil {
			return empty, err
		}
		added = append(added, account)
	}
	err = rows.Err()
	if err != nil {
		return empty, DuplicateRecord(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM guild_invites WHERE guild_id = $1 AND account_id = ANY($2::varchar[])`, guild, accounts); err != nil {
		return empty, err
	}
	if len(added) != 0 {
		if err := markGuildMembershipChanged(ctx, tx, guild); err != nil {
			return empty, err
		}
		state.revision++
		event := "guild-join/" + guild + "/" + strconv.FormatInt(state.revision, 10)
		for _, account := range added {
			if err := resolveGuildApplicationsOnAdmission(ctx, tx, guild, account); err != nil {
				return empty, err
			}
			if err := notify(ctx, tx, account, event, "guild_joined", map[string]string{"guild_id": guild, "name": state.name}); err != nil {
				return empty, err
			}
		}
	}
	return operatorGuildAddReceipt{Added: int64(len(added)), Revision: strconv.FormatInt(state.revision, 10)}, nil
}

func (a *API) patchOperatorGuildMember(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		operatorGuildCommand
		Role string `json:"role"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if input.Role != "member" && input.Role != "officer" {
		return ErrInvalid
	}
	return emptyResponse(w, a.changeOperatorGuildMember(r, actor, input.operatorGuildCommand, input.Role))
}

func (a *API) removeOperatorGuildMember(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var command operatorGuildCommand
	if err := ReadJSON(w, r, &command); err != nil {
		return err
	}
	return emptyResponse(w, a.changeOperatorGuildMember(r, actor, command, ""))
}

func (a *API) changeOperatorGuildMember(r *http.Request, actor Identity, command operatorGuildCommand, role string) error {
	account := r.PathValue("account")
	if !ValidKey(account, 64) {
		return ErrInvalid
	}
	action := "update_guild_member"
	if role == "" {
		action = "remove_guild_member"
	}
	ctx := r.Context()
	audit := struct {
		Account string `json:"account_id"`
		Role    string `json:"role,omitempty"`
	}{account, role}
	var accounts []string
	if role == "officer" {
		accounts = []string{account}
	}
	_, err := recordOperatorGuildChange(a, r, actor, operatorGuildWrite, action, command, audit, accounts,
		func(tx *sql.Tx, guild string, state operatorGuildState) (struct{}, error) {
			return struct{}{}, applyOperatorGuildMember(ctx, tx, guild, state.owner, account, role)
		})
	return err
}

func applyOperatorGuildMember(ctx context.Context, tx *sql.Tx, guild, owner, account, role string) error {
	if account == owner {
		return ErrConflict
	}
	currentRole, err := guildRole(ctx, tx, guild, account)
	if errors.Is(err, ErrForbidden) {
		return ErrNotFound
	}
	if err != nil || role == currentRole {
		return err
	}
	if role == "" {
		_, err = tx.ExecContext(ctx, `DELETE FROM guild_members WHERE guild_id = $1 AND account_id = $2`, guild, account)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE guild_members SET member_role = $3 WHERE guild_id = $1 AND account_id = $2`, guild, account, role)
	}
	if err != nil {
		return err
	}
	return markGuildMembershipChanged(ctx, tx, guild)
}

func (a *API) transferOperatorGuildOwner(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		operatorGuildCommand
		Account string `json:"account_id"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if !ValidKey(input.Account, 64) {
		return ErrInvalid
	}
	ctx := r.Context()
	audit := struct {
		Account string `json:"account_id"`
	}{input.Account}
	_, err := recordOperatorGuildChange(a, r, actor, operatorGuildWrite, "transfer_guild_owner", input.operatorGuildCommand,
		audit, []string{input.Account}, func(tx *sql.Tx, guild string, state operatorGuildState) (struct{}, error) {
			return struct{}{}, applyOperatorGuildTransfer(ctx, tx, guild, state.owner, input.Account)
		})
	return emptyResponse(w, err)
}

func applyOperatorGuildTransfer(ctx context.Context, tx *sql.Tx, guild, owner, successor string) error {
	if successor == owner {
		return nil
	}
	if _, err := guildRole(ctx, tx, guild, successor); err != nil {
		if errors.Is(err, ErrForbidden) {
			return ErrNotFound
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE guild_members SET member_role = 'officer' WHERE guild_id = $1 AND account_id = $2`, guild, owner); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE guild_members SET member_role = 'owner' WHERE guild_id = $1 AND account_id = $2`, guild, successor); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE guilds SET owner_id = $2 WHERE id = $1`, guild, successor); err != nil {
		return err
	}
	return markGuildMembershipChanged(ctx, tx, guild)
}

func (a *API) disbandOperatorGuild(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var command operatorGuildCommand
	if err := ReadJSON(w, r, &command); err != nil {
		return err
	}
	_, err := recordOperatorGuildChange(a, r, actor, operatorGuildDelete, "disband_guild", command, nil, nil,
		func(tx *sql.Tx, guild string, _ operatorGuildState) (struct{}, error) {
			return struct{}{}, deleteGuild(r.Context(), tx, guild)
		})
	return emptyResponse(w, err)
}
