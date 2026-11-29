package staff

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

// RequireActiveAdminTx checks the current administrator role after the
// request edge has verified the operator's session.
func RequireActiveAdminTx(ctx context.Context, tx *sql.Tx, account string) error {
	var admin string
	err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND role = 'admin'
		AND (banned_until IS NULL OR banned_until <= statement_timestamp())`, account).Scan(&admin)
	if isMissing(err) {
		return identity.ErrForbidden
	}
	return err
}

func RequireTx(ctx context.Context, tx *sql.Tx, actor identity.Identity, keys ...string) error {
	if actor.Scope != "operator" {
		return ErrForbidden
	}
	access, err := ResolveAccess(ctx, tx, actor)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if !access.Allows(key) {
			return ErrForbidden
		}
	}
	return nil
}

type Access struct {
	Role        identity.Role `json:"role"`
	Template    string        `json:"template,omitempty"`
	Permissions []string      `json:"permissions"`
}

func (a Access) Allows(permission string) bool {
	return slices.Contains(a.Permissions, permission)
}

func ResolveAccess(ctx context.Context, db rowQuery, actor identity.Identity) (Access, error) {
	access := Access{Permissions: make([]string, 0, len(permissionMinimums))}
	var grants []byte
	err := db.QueryRowContext(ctx, `SELECT a.role, COALESCE(a.operator_acl_key, ''), p.permissions
		FROM accounts a LEFT JOIN operator_acl_templates p ON p.template_key = a.operator_acl_key
		WHERE a.id = $1 AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())`, actor.ID).
		Scan(&access.Role, &access.Template, &grants)
	if isMissing(err) || err == nil && (access.Role != actor.Role || access.Role.Level() < identity.Moderator.Level()) {
		return Access{}, ErrForbidden
	}
	if err != nil {
		return Access{}, err
	}
	var allowed []string
	if access.Template != "" {
		if err := json.Unmarshal(grants, &allowed); err != nil {
			return Access{}, err
		}
	}
	for _, key := range permissionKeys {
		if access.Role.Level() >= permissionMinimums[key].Level() && (access.Template == "" || slices.Contains(allowed, key)) {
			access.Permissions = append(access.Permissions, key)
		}
	}
	return access, nil
}

// Authorize checks the authenticated role then resolves a template when the
// role does not already imply full operator permissions.
func Authorize(ctx context.Context, db rowQuery, actor identity.Identity, permission string) error {
	minimum, known := permissionMinimums[permission]
	if !known || actor.Scope != "operator" || actor.Role.Level() < minimum.Level() {
		return ErrForbidden
	}
	if actor.Role == identity.Admin {
		return nil
	}
	access, err := ResolveAccess(ctx, db, actor)
	if err != nil {
		return err
	}
	if !access.Allows(permission) {
		return ErrForbidden
	}
	return nil
}
