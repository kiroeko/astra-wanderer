package guilds

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"slices"

	guildapp "github.com/kiroeko/astra-wanderer/server/platform/application/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (a endpoints) registerOperatorGuildWriteRoutes() {
	const path = "/v1/admin/guilds/{guild}"
	a.operator("PATCH "+path, operatorGuildWrite, a.patchOperatorGuildProfile)
	a.operator("POST "+path+"/members", operatorGuildWrite, a.addOperatorGuildMembers)
	a.operator("PATCH "+path+"/members/{account}", operatorGuildWrite, a.patchOperatorGuildMember)
	a.operator("DELETE "+path+"/members/{account}", operatorGuildWrite, a.removeOperatorGuildMember)
	a.operator("POST "+path+"/owner", operatorGuildWrite, a.transferOperatorGuildOwner)
	a.operator("DELETE "+path, operatorGuildDelete, a.disbandOperatorGuild)
}

type operatorGuildCommand = guildapp.RevisionCommand

func recordOperatorGuildChange[T any](a endpoints, r *http.Request, actor identity.Identity, permission, action string,
	command operatorGuildCommand, input any, accounts []string,
	change func(*sql.Tx, string, guilds.LockedState) (T, error)) (T, error) {
	return guildapp.RecordRevisionChange(r.Context(), a.commands, actor, permission, action,
		r.PathValue("guild"), r.Header.Get("Idempotency-Key"), command, input, accounts, change)
}

func (a endpoints) patchOperatorGuildProfile(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	var input struct {
		operatorGuildCommand
		guilds.OperatorProfilePatch
	}
	if err := httpjson.Read(w, r, &input); err != nil {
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
	return httpjson.NoContent(w, err)
}

func (a endpoints) addOperatorGuildMembers(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	var input struct {
		operatorGuildCommand
		Accounts []string `json:"accounts"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	if len(input.Accounts) < 1 || len(input.Accounts) > guilds.MaxMembers {
		return guilds.ErrInvalid
	}
	for _, account := range input.Accounts {
		if !keys.Valid(account, 64) {
			return guilds.ErrInvalid
		}
	}
	slices.Sort(input.Accounts)
	accounts := slices.Compact(input.Accounts)
	ctx := r.Context()
	receipt, err := recordOperatorGuildChange(a, r, actor, operatorGuildWrite, "add_guild_members", input.operatorGuildCommand,
		struct {
			Accounts []string `json:"accounts"`
		}{accounts}, accounts, func(tx *sql.Tx, guild string, state guilds.LockedState) (guilds.AddMembersReceipt, error) {
			return a.store.AddMembersTx(ctx, tx, guild, state, accounts)
		})
	return httpjson.OK(w, receipt, err)
}

func (a endpoints) patchOperatorGuildMember(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	var input struct {
		operatorGuildCommand
		Role string `json:"role"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	if input.Role != "member" && input.Role != "officer" {
		return guilds.ErrInvalid
	}
	return httpjson.NoContent(w, a.changeOperatorGuildMember(r, actor, input.operatorGuildCommand, input.Role))
}

func (a endpoints) removeOperatorGuildMember(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	var command operatorGuildCommand
	if err := httpjson.Read(w, r, &command); err != nil {
		return err
	}
	return httpjson.NoContent(w, a.changeOperatorGuildMember(r, actor, command, ""))
}

func (a endpoints) changeOperatorGuildMember(r *http.Request, actor identity.Identity, command operatorGuildCommand, role string) error {
	account := r.PathValue("account")
	if !keys.Valid(account, 64) {
		return guilds.ErrInvalid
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
			return struct{}{}, a.store.ChangeMemberTx(ctx, tx, guild, state.Owner, account, role)
		})
	return err
}

func (a endpoints) transferOperatorGuildOwner(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	var input struct {
		operatorGuildCommand
		Account string `json:"account_id"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	if !keys.Valid(input.Account, 64) {
		return guilds.ErrInvalid
	}
	ctx := r.Context()
	audit := struct {
		Account string `json:"account_id"`
	}{input.Account}
	_, err := recordOperatorGuildChange(a, r, actor, operatorGuildWrite, "transfer_guild_owner", input.operatorGuildCommand,
		audit, []string{input.Account}, func(tx *sql.Tx, guild string, state guilds.LockedState) (struct{}, error) {
			return struct{}{}, a.store.TransferTx(ctx, tx, guild, state.Owner, input.Account)
		})
	return httpjson.NoContent(w, err)
}

func (a endpoints) disbandOperatorGuild(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
	var command operatorGuildCommand
	if err := httpjson.Read(w, r, &command); err != nil {
		return err
	}
	_, err := recordOperatorGuildChange(a, r, actor, operatorGuildDelete, "disband_guild", command, nil, nil,
		func(tx *sql.Tx, guild string, _ guilds.LockedState) (struct{}, error) {
			return struct{}{}, a.store.DeleteTx(r.Context(), tx, guild)
		})
	return httpjson.NoContent(w, err)
}
