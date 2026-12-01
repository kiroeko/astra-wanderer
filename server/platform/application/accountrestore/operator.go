package accountrestore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

const Permission = "accounts.import"

// GamePlan restores the validated game-owned archive within the account transaction.
type GamePlan struct {
	Sections []string
	Skipped  []string
	Apply    func(context.Context, *sql.Tx, string, map[string]string) error
}

type PrepareGameRestore func(json.RawMessage, []string) (GamePlan, error)

type Request struct {
	Target, Key, Reason       string
	Username, Email, Password string
	ArchiveHash               [32]byte
}

type Receipt struct {
	AccountID      string            `json:"account_id"`
	Characters     map[string]string `json:"characters"`
	StorageObjects int               `json:"storage_objects"`
	SaveSlots      int               `json:"save_slots"`
}

type Effects struct {
	// Hold the host's room and match gates until the import transaction ends.
	LockActivity func(context.Context, *sql.Tx) (release func(), err error)
	// Check the target after the account lock and before any snapshot writes.
	CheckActivity func(context.Context, *sql.Tx, string) error
	RestoreGame   func(context.Context, *sql.Tx, string, map[string]string) error
}

func Apply(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, actor identity.Identity, access [32]byte,
	currency string, collections []string, request Request, snapshot Snapshot, effects Effects) (Receipt, error) {
	var empty Receipt
	if db == nil || passwords == nil || !keys.Valid(request.Key, 96) || request.Target != "" && !keys.Valid(request.Target, 64) {
		return empty, postgres.ErrInvalid
	}
	if request.Target == actor.ID {
		return empty, identity.ErrForbidden
	}
	var private []byte
	action, auditKey := "restore_player_account", request.Target
	accounts := []string{actor.ID}
	if request.Target == "" {
		username, validUsername := identity.NormalizeUsername(request.Username)
		email, validEmail := identity.NormalizeOptionalEmail(request.Email)
		if !validUsername || !validEmail || !credentials.ValidPassword(request.Password) || !keys.ValidDisplayName(snapshot.DisplayName) {
			return empty, postgres.ErrInvalid
		}
		request.Username, request.Email = username, email
		action, auditKey = "create_player_from_archive", "new-account"
		salt := sha256.Sum256([]byte("account-import:" + actor.ID + ":" + request.Key))
		digest, err := passwords.Fingerprint(ctx, request.Password, salt)
		if err != nil {
			return empty, err
		}
		private = append(digest, []byte(request.Username+"\x00"+request.Email)...)
	} else {
		accounts = append(accounts, request.Target)
		slices.Sort(accounts)
	}
	audit := struct {
		SHA256     string `json:"archive_sha256"`
		Characters int    `json:"characters"`
		Objects    int    `json:"storage_objects"`
		SaveSlots  int    `json:"save_slots"`
	}{hex.EncodeToString(request.ArchiveHash[:]), len(snapshot.Characters), len(snapshot.Objects), len(snapshot.SaveSlots)}

	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	var writer Writer
	guard := func(tx *sql.Tx) error {
		var err error
		writer, err = LockCollectionsTx(ctx, tx, collections)
		if err != nil {
			return err
		}
		if request.Target != "" && effects.LockActivity != nil {
			release, err = effects.LockActivity(ctx, tx)
			if err != nil {
				return err
			}
		}
		if err := identity.LockAccounts(ctx, tx, accounts...); err != nil {
			if postgres.IsMissing(err) {
				return postgres.ErrNotFound
			}
			return err
		}
		if err := staff.RequireTx(ctx, tx, actor, Permission); err != nil {
			return err
		}
		return identity.LockAccessSession(ctx, tx, actor, access)
	}
	result, err := staff.RecordChangeWithFingerprint(ctx, db, actor, Permission, request.Key, action, auditKey,
		request.Reason, audit, private, func(result Receipt) string { return result.AccountID },
		func(tx *sql.Tx) (Receipt, error) {
			account, err := restoreTarget(ctx, tx, passwords, request, snapshot.DisplayName, effects.CheckActivity)
			if err != nil {
				return empty, err
			}
			mapping, err := writer.Restore(ctx, account, rand.Text(), currency, snapshot)
			if err != nil {
				return empty, err
			}
			if effects.RestoreGame != nil {
				if err := effects.RestoreGame(ctx, tx, account, mapping); err != nil {
					return empty, err
				}
			}
			return Receipt{AccountID: account, Characters: mapping, StorageObjects: len(snapshot.Objects), SaveSlots: len(snapshot.SaveSlots)}, nil
		}, guard)
	switch err {
	case staff.ErrInvalid:
		return empty, postgres.ErrInvalid
	case staff.ErrConflict:
		return empty, postgres.ErrConflict
	case nil:
		if result.AccountID == "" {
			return empty, postgres.ErrNotFound
		}
	}
	return result, err
}

func restoreTarget(ctx context.Context, tx *sql.Tx, passwords *credentials.Passwords, request Request, displayName string,
	checkActivity func(context.Context, *sql.Tx, string) error) (string, error) {
	if request.Target == "" {
		account, err := identity.CreatePasswordAccount(ctx, tx, passwords, identity.PasswordRegistration{
			Username: request.Username, Email: request.Email, DisplayName: displayName, Password: request.Password,
		}, identity.Player)
		return account.ID, postgres.DuplicateRecord(err)
	}
	var role identity.Role
	if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1`, request.Target).Scan(&role); err != nil {
		return "", err
	}
	if role != identity.Player {
		return "", identity.ErrForbidden
	}
	if checkActivity != nil {
		if err := checkActivity(ctx, tx, request.Target); err != nil {
			return "", err
		}
	}
	return request.Target, nil
}
