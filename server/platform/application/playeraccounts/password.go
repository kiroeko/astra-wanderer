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
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/gameaccess"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

const ResetPasswordPermission = "accounts.password"

// ResetPassword replaces the player's password, invalidates existing access,
// and records one operator receipt in the same transaction.
func ResetPassword(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, actor identity.Identity, access [32]byte,
	account, requestKey, reason, password string) error {
	if !keys.Valid(account, 64) || !keys.Valid(requestKey, 96) || !staff.ValidReason(strings.TrimSpace(reason)) ||
		!credentials.ValidPassword(password) {
		return postgres.ErrInvalid
	}
	salt := sha256.Sum256([]byte("reset-player-password:" + actor.ID + ":" + requestKey))
	fingerprint, err := passwords.Fingerprint(ctx, password, salt)
	if err != nil {
		return err
	}
	record, err := passwords.Record(ctx, password)
	if err != nil {
		return err
	}
	guard := func(tx *sql.Tx) error {
		if err := staff.LockManagedAccountTx(ctx, tx, actor, account); err != nil {
			if errors.Is(err, staff.ErrNotFound) {
				return postgres.ErrNotFound
			}
			return err
		}
		return identity.LockAccessSession(ctx, tx, actor, access)
	}
	_, err = staff.RecordChangeWithFingerprint(ctx, db, actor, ResetPasswordPermission, requestKey, "reset_player_password", account,
		reason, struct{}{}, fingerprint, nil, func(tx *sql.Tx) (struct{}, error) {
			if _, err := gameaccess.RevokeAccountGameSessionsTx(ctx, tx, account); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, identity.ReplacePlayerPasswordTx(ctx, tx, account, record)
		}, guard)
	return err
}
