package playeraccounts

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

const Permission = "accounts.create"

// Initialize runs the game's new-player writes in the account creation transaction.
type Initialize func(context.Context, *sql.Tx, identity.Account) (characters.Profile, error)

type Provisioned struct {
	Account   identity.Account   `json:"account"`
	Character characters.Profile `json:"character"`
}

func Register(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, registration identity.PasswordRegistration,
	initialize Initialize) (identity.Account, error) {
	result, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (Provisioned, error) {
		return create(ctx, tx, passwords, registration, initialize)
	})
	return result.Account, err
}

func create(ctx context.Context, tx *sql.Tx, passwords *credentials.Passwords, registration identity.PasswordRegistration,
	initialize Initialize) (Provisioned, error) {
	account, err := identity.CreatePasswordAccount(ctx, tx, passwords, registration, identity.Player)
	if errors.Is(err, identity.ErrInvalidAccount) {
		return Provisioned{}, postgres.ErrInvalid
	}
	if err != nil {
		return Provisioned{}, postgres.DuplicateRecord(err)
	}
	result := Provisioned{Account: account}
	if initialize != nil {
		result.Character, err = initialize(ctx, tx, account)
	}
	return result, err
}

// Provision commits the player login, starter save and operator audit together.
func Provision(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, actor identity.Identity, access [32]byte,
	requestKey, reason string, registration identity.PasswordRegistration, initialize Initialize) (Provisioned, error) {
	username, validUsername := identity.NormalizeUsername(registration.Username)
	email, validEmail := identity.NormalizeOptionalEmail(registration.Email)
	name := strings.TrimSpace(registration.DisplayName)
	if !validUsername || !validEmail || !keys.ValidDisplayName(name) || !credentials.ValidPassword(registration.Password) ||
		initialize == nil || !keys.Valid(requestKey, 96) || !staff.ValidReason(strings.TrimSpace(reason)) {
		return Provisioned{}, postgres.ErrInvalid
	}
	registration.Username, registration.Email, registration.DisplayName = username, email, name
	salt := sha256.Sum256([]byte("player-provision:" + actor.ID + ":" + requestKey))
	private, err := passwords.Fingerprint(ctx, registration.Password, salt)
	if err != nil {
		return Provisioned{}, err
	}
	audit := struct {
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
	}{username, name}
	guard := func(tx *sql.Tx) error {
		if err := identity.LockAccounts(ctx, tx, actor.ID); err != nil {
			if postgres.IsMissing(err) {
				return identity.ErrForbidden
			}
			return err
		}
		if err := identity.LockAccessSession(ctx, tx, actor, access); err != nil {
			return err
		}
		return staff.RequireTx(ctx, tx, actor, Permission)
	}
	return staff.RecordChangeWithFingerprint(ctx, db, actor, Permission, requestKey, "create_player_account", username,
		reason, audit, append(private, []byte(email)...), func(result Provisioned) string { return result.Account.ID },
		func(tx *sql.Tx) (Provisioned, error) {
			return create(ctx, tx, passwords, registration, initialize)
		}, guard)
}
