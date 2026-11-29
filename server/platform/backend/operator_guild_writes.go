package backend

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

const (
	operatorGuildWrite  = "guilds.write"
	operatorGuildDelete = "guilds.delete"
)

type operatorGuildCommand struct {
	Revision string `json:"revision"`
	Reason   string `json:"reason"`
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
	change func(*sql.Tx, string, guilds.LockedState) (T, error)) (T, error) {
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
			state, err := guilds.LockStateTx(ctx, tx, guild, revision)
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

func (a *API) patchOperatorGuildProfile(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		operatorGuildCommand
		guilds.OperatorProfilePatch
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	patch := input.OperatorProfilePatch
	if err := patch.Validate(); err != nil {
		return err
	}
	// Metadata is opaque game data. Retain its fingerprint in the audit trail.
	audit := struct {
		guilds.OperatorProfilePatch
		MetadataDigest string `json:"metadata_sha256,omitempty"`
	}{OperatorProfilePatch: patch}
	if patch.Metadata != nil {
		digest := sha256.Sum256(patch.Metadata)
		audit.Metadata, audit.MetadataDigest = nil, hex.EncodeToString(digest[:])
	}
	ctx := r.Context()
	_, err := recordOperatorGuildChange(a, r, actor, operatorGuildWrite, "update_guild", input.operatorGuildCommand, audit, nil,
		func(tx *sql.Tx, guild string, _ guilds.LockedState) (struct{}, error) {
			return struct{}{}, guilds.ApplyProfileTx(ctx, tx, guild, patch.ProfileFields, patch.Metadata, patch.MaxMembers)
		})
	return emptyResponse(w, err)
}

func (a *API) addOperatorGuildMembers(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		operatorGuildCommand
		Accounts []string `json:"accounts"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if len(input.Accounts) < 1 || len(input.Accounts) > guilds.MaxMembers {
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
		}{accounts}, accounts, func(tx *sql.Tx, guild string, state guilds.LockedState) (guilds.AddMembersReceipt, error) {
			return a.store.Guilds.AddMembersTx(ctx, tx, guild, state, accounts)
		})
	return Respond(w, receipt, err)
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
		func(tx *sql.Tx, guild string, state guilds.LockedState) (struct{}, error) {
			return struct{}{}, a.store.Guilds.ChangeMemberTx(ctx, tx, guild, state.Owner, account, role)
		})
	return err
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
		audit, []string{input.Account}, func(tx *sql.Tx, guild string, state guilds.LockedState) (struct{}, error) {
			return struct{}{}, a.store.Guilds.TransferTx(ctx, tx, guild, state.Owner, input.Account)
		})
	return emptyResponse(w, err)
}

func (a *API) disbandOperatorGuild(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var command operatorGuildCommand
	if err := ReadJSON(w, r, &command); err != nil {
		return err
	}
	_, err := recordOperatorGuildChange(a, r, actor, operatorGuildDelete, "disband_guild", command, nil, nil,
		func(tx *sql.Tx, guild string, _ guilds.LockedState) (struct{}, error) {
			return struct{}{}, a.store.Guilds.DeleteTx(r.Context(), tx, guild)
		})
	return emptyResponse(w, err)
}
