package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type AdministratorDefinition struct {
	Username    string `json:"username"`
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

// ProvisionAdministrators creates the full set of definitions in one
// transaction. Reapplying a definition preserves its account and credentials.
func (s *Store) ProvisionAdministrators(ctx context.Context, definitions []AdministratorDefinition) ([]Account, error) {
	accounts := make([]Account, 0, len(definitions))
	usernames := make(map[string]bool, len(definitions))
	emails := make(map[string]bool, len(definitions))
	for i, definition := range definitions {
		username, userOK := identity.NormalizeUsername(definition.Username)
		email, emailOK := identity.NormalizeOptionalEmail(definition.Email)
		name := strings.TrimSpace(definition.DisplayName)
		if !userOK || !emailOK || !validName(name) || !validPassword(definition.Password) {
			return nil, fmt.Errorf("administrator %d: %w", i+1, ErrInvalid)
		}
		if usernames[username] || email != "" && emails[email] {
			return nil, fmt.Errorf("administrator %d: %w", i+1, ErrConflict)
		}
		usernames[username] = true
		if email != "" {
			emails[email] = true
		}
		accounts = append(accounts, Account{Username: username, Email: email, DisplayName: name, Role: Admin})
	}
	if len(accounts) == 0 {
		return accounts, nil
	}
	return InTx(ctx, s, func(tx *sql.Tx) ([]Account, error) {
		// Serialize provisioning regardless of the order of an administrator list.
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('astra:administrators', 0))`); err != nil {
			return nil, err
		}
		for i, account := range accounts {
			provisioned, err := s.provisionAdministrator(ctx, tx, account, definitions[i].Password)
			if err != nil {
				return nil, fmt.Errorf("administrator %d: %w", i+1, err)
			}
			accounts[i] = provisioned
		}
		return accounts, nil
	})
}

func (s *Store) provisionAdministrator(ctx context.Context, tx *sql.Tx, requested Account, password string) (Account, error) {
	existing := Account{Username: requested.Username}
	var record []byte
	err := tx.QueryRowContext(ctx, `SELECT id, email, display_name, role, password_hash FROM accounts
		WHERE username = $1 AND username <> '' FOR UPDATE`, requested.Username).
		Scan(&existing.ID, &existing.Email, &existing.DisplayName, &existing.Role, &record)
	if IsMissing(err) {
		record, err = s.passwords.Record(ctx, password)
		if err != nil {
			return Account{}, err
		}
		requested.ID = rand.Text()
		return requested, DuplicateRecord(identity.InsertAccount(ctx, tx, requested, record, "", false))
	}
	if err != nil {
		return Account{}, err
	}
	requested.ID = existing.ID
	if requested != existing {
		return Account{}, ErrConflict
	}
	matches, err := s.passwords.Matches(ctx, password, record)
	if err != nil {
		return Account{}, err
	}
	if !matches {
		return Account{}, ErrConflict
	}
	return existing, nil
}
