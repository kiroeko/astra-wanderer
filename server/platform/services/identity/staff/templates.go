package staff

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type Template struct {
	Key         string   `json:"key"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
	Revision    string   `json:"revision"`
}

func scanOperatorTemplate(row interface{ Scan(...any) error }) (Template, error) {
	var item Template
	var raw []byte
	err := row.Scan(&item.Key, &item.Name, &item.Description, &raw, &item.Revision)
	if isMissing(err) {
		return Template{}, ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(raw, &item.Permissions)
	}
	return item, err
}

const operatorTemplateColumns = "template_key, name, description, permissions, revision"

type PermissionRule struct {
	Key     string        `json:"key"`
	Minimum identity.Role `json:"minimum"`
}

type TemplatePage struct {
	Templates []Template       `json:"templates"`
	Rules     []PermissionRule `json:"rules"`
	Next      string           `json:"next,omitempty"`
}

func ListTemplates(ctx context.Context, db *sql.DB, after string, limit int) (TemplatePage, error) {
	if after != "" && !keys.Valid(after, 48) || limit < 1 || limit > 100 {
		return TemplatePage{}, ErrInvalid
	}
	rows, err := db.QueryContext(ctx, `SELECT `+operatorTemplateColumns+` FROM operator_acl_templates
		WHERE template_key > $1 ORDER BY template_key LIMIT $2`, after, limit+1)
	if err != nil {
		return TemplatePage{}, err
	}
	defer rows.Close()
	page := TemplatePage{Templates: make([]Template, 0, limit), Rules: make([]PermissionRule, 0, len(permissionKeys))}
	for rows.Next() {
		item, err := scanOperatorTemplate(rows)
		if err != nil {
			return TemplatePage{}, err
		}
		if len(page.Templates) == limit {
			page.Next = page.Templates[limit-1].Key
			break
		}
		page.Templates = append(page.Templates, item)
	}
	for _, key := range permissionKeys {
		if minimum := permissionMinimums[key]; minimum != identity.Admin {
			page.Rules = append(page.Rules, PermissionRule{Key: key, Minimum: minimum})
		}
	}
	return page, rows.Err()
}

func SaveTemplateTx(ctx context.Context, tx *sql.Tx, input Template, create bool) (Template, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.Description = strings.TrimSpace(input.Description)
	if !keys.Valid(input.Key, 48) || !keys.ValidDisplayName(input.Name) || utf8.RuneCountInString(input.Description) > 256 ||
		input.Permissions == nil || len(input.Permissions) > len(permissionMinimums) ||
		create && input.Revision != "" || !create && !validRevision(input.Revision) {
		return Template{}, ErrInvalid
	}
	seen := make(map[string]bool, len(input.Permissions))
	for _, key := range input.Permissions {
		role, valid := permissionMinimums[key]
		if !valid || role == identity.Admin || seen[key] {
			return Template{}, ErrInvalid
		}
		seen[key] = true
	}
	input.Permissions = slices.Clone(input.Permissions)
	slices.Sort(input.Permissions)
	raw, err := json.Marshal(input.Permissions)
	if err != nil {
		return Template{}, err
	}
	previous := input.Revision
	input.Revision = rand.Text()
	if create {
		_, err = tx.ExecContext(ctx, `INSERT INTO operator_acl_templates (`+operatorTemplateColumns+`) VALUES ($1, $2, $3, $4, $5)`,
			input.Key, input.Name, input.Description, raw, input.Revision)
		if sqlState(err) == "23505" {
			err = ErrConflict
		}
	} else {
		err = lockOperatorTemplate(ctx, tx, input.Key, previous)
		if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE operator_acl_templates SET name = $1, description = $2, permissions = $3, revision = $4
					WHERE template_key = $5`, input.Name, input.Description, raw, input.Revision, input.Key)
		}
	}
	if err != nil {
		return Template{}, err
	}
	return input, nil
}

func lockOperatorTemplate(ctx context.Context, tx *sql.Tx, key, expected string) error {
	var revision string
	err := tx.QueryRowContext(ctx, "SELECT revision FROM operator_acl_templates WHERE template_key = $1 FOR UPDATE", key).Scan(&revision)
	if isMissing(err) {
		return ErrNotFound
	}
	if err == nil && revision != expected {
		return ErrConflict
	}
	return err
}

func DeleteTemplateTx(ctx context.Context, tx *sql.Tx, key, revision string) error {
	if !keys.Valid(key, 48) || !validRevision(revision) {
		return ErrInvalid
	}
	if err := lockOperatorTemplate(ctx, tx, key, revision); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM operator_acl_templates WHERE template_key = $1", key); err != nil {
		if sqlState(err) == "23503" {
			return ErrConflict
		}
		return err
	}
	return nil
}

// AssignTemplateTx changes a managed staff account only if the caller's previous assignment matches.
func AssignTemplateTx(ctx context.Context, tx *sql.Tx, actor identity.Identity, target, previous, next string) (bool, error) {
	if !keys.Valid(target, 64) || previous != "" && !keys.Valid(previous, 48) || next != "" && !keys.Valid(next, 48) {
		return false, ErrInvalid
	}
	if err := LockManagedAccountTx(ctx, tx, actor, target); err != nil {
		return false, err
	}
	var role identity.Role
	var current string
	if err := tx.QueryRowContext(ctx, `SELECT role, COALESCE(operator_acl_key, '') FROM accounts WHERE id = $1`, target).
		Scan(&role, &current); err != nil {
		return false, err
	}
	if role.Level() < identity.Moderator.Level() && next != "" {
		return false, ErrForbidden
	}
	if current != previous {
		return false, ErrConflict
	}
	if current == next {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET operator_acl_key = NULLIF($1, '') WHERE id = $2`, next, target); err != nil {
		if sqlState(err) == "23503" {
			return false, ErrNotFound
		}
		return false, err
	}
	return true, nil
}
