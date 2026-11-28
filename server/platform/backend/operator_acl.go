package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

var operatorRules = map[string]Role{
	"accounts.read": Moderator, "accounts.ban": Moderator,
	"accounts.identity": Operator, "accounts.social.read": Operator, "accounts.social.write": Operator,
	unlinkPlatformPermission: Admin, revokeGameSessionsPermission: Operator,
	readGameSessionsPermission: Operator, disconnectGameSessionPermission: Operator,
	accountProfileWritePermission: Operator,
	"accounts.role":               Admin, "accounts.mfa": Admin, "accounts.password": Admin,
	"accounts.export": Admin, "accounts.delete": Admin, accountImportPermission: Admin,
	"staff.manage": Admin,
	"notes.read":   Operator, "notes.write": Operator, "notes.delete": Operator,
	"characters.read": Operator, "characters.grant": Admin, assetReconcilePermission: Admin, assetLedgerAnnotatePermission: Operator,
	rewardDeliveryReadPermission: Operator, rewardDeliveryRetryPermission: Admin,
	"purchases.read": Operator,
	"rooms.read":     Moderator, "rooms.kick": Moderator, "rooms.close": Operator,
	"rooms.listing": Operator, "rooms.admission": Operator, "rooms.inspect": Operator, "nodes.drain": Operator, "nodes.placement": Operator,
	"metrics.read": Operator, "hosts.config": Operator, "hosts.profile": Admin, "audit.read": Operator, "chat.read": Moderator, "chat.delete": Moderator,
	"chat.private": Operator, "chat.purge": Operator,
	"guilds.read": Operator, "guilds.write": Operator, "guilds.delete": Admin, "guilds.export": Admin,
	"seasons.read": Moderator, "seasons.write": Operator,
	"tournaments.read": Operator, "tournaments.write": Operator,
	"rankings.read": Operator, "rankings.write": Admin, "rankings.delete": Admin,
	"configs.read": Operator, "configs.write": Operator,
	"segments.read": Operator,
	"runtime.read":  Operator, "runtime.write": Operator,
	"storage.read": Operator, "storage.write": Admin, "storage.delete": Admin,
	storageImportPermission: Admin,
	scopedStoragePermission: Moderator, storageGrantsPermission: Admin,
	"announcements.read": Operator, "announcements.send": Admin,
	"notifications.read": Operator, "notifications.delete": Admin,
	"acl.manage":             Admin,
	operationsReadPermission: Operator, operationsInvokePermission: Operator, operationsMutatePermission: Operator,
	operatorAnalyticsPermission: Operator,
}

var operatorRuleKeys = slices.Sorted(maps.Keys(operatorRules))

func requireOperatorPermissions(ctx context.Context, tx *sql.Tx, actor Identity, keys ...string) error {
	if actor.Scope != "operator" {
		return ErrForbidden
	}
	access, err := readOperatorAccess(ctx, tx, actor)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if !slices.Contains(access.Permissions, key) {
			return ErrForbidden
		}
	}
	return nil
}

type operatorAccess struct {
	Role        Role     `json:"role"`
	Template    string   `json:"template,omitempty"`
	Permissions []string `json:"permissions"`
}

func (s *Store) readOperatorAccess(ctx context.Context, actor Identity) (operatorAccess, error) {
	return readOperatorAccess(ctx, s.db, actor)
}

func readOperatorAccess(ctx context.Context, db rowQuery, actor Identity) (operatorAccess, error) {
	access := operatorAccess{Permissions: make([]string, 0, len(operatorRules))}
	var grants []byte
	err := db.QueryRowContext(ctx, `SELECT a.role, COALESCE(a.operator_acl_key, ''), p.permissions
		FROM accounts a LEFT JOIN operator_acl_templates p ON p.template_key = a.operator_acl_key
		WHERE a.id = $1 AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())`, actor.ID).
		Scan(&access.Role, &access.Template, &grants)
	if IsMissing(err) || err == nil && (access.Role != actor.Role || roleLevel(access.Role) < roleLevel(Moderator)) {
		return operatorAccess{}, ErrForbidden
	}
	if err != nil {
		return operatorAccess{}, err
	}
	var allowed []string
	if access.Template != "" {
		if err := json.Unmarshal(grants, &allowed); err != nil {
			return operatorAccess{}, err
		}
	}
	for _, key := range operatorRuleKeys {
		if roleLevel(access.Role) >= roleLevel(operatorRules[key]) && (access.Template == "" || slices.Contains(allowed, key)) {
			access.Permissions = append(access.Permissions, key)
		}
	}
	return access, nil
}

type operatorTemplate struct {
	Key         string   `json:"key"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
	Revision    string   `json:"revision"`
}

func scanOperatorTemplate(row interface{ Scan(...any) error }) (operatorTemplate, error) {
	var item operatorTemplate
	var raw []byte
	err := row.Scan(&item.Key, &item.Name, &item.Description, &raw, &item.Revision)
	if IsMissing(err) {
		return operatorTemplate{}, ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(raw, &item.Permissions)
	}
	return item, err
}

const operatorTemplateColumns = "template_key, name, description, permissions, revision"

type operatorRule struct {
	Key     string `json:"key"`
	Minimum Role   `json:"minimum"`
}

type operatorTemplatePage struct {
	Templates []operatorTemplate `json:"templates"`
	Rules     []operatorRule     `json:"rules"`
	Next      string             `json:"next,omitempty"`
}

func (s *Store) listOperatorTemplates(ctx context.Context, after string, limit int) (operatorTemplatePage, error) {
	if after != "" && !ValidKey(after, 48) || limit < 1 || limit > 100 {
		return operatorTemplatePage{}, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+operatorTemplateColumns+` FROM operator_acl_templates
		WHERE template_key > $1 ORDER BY template_key LIMIT $2`, after, limit+1)
	if err != nil {
		return operatorTemplatePage{}, err
	}
	defer rows.Close()
	page := operatorTemplatePage{Templates: make([]operatorTemplate, 0, limit), Rules: make([]operatorRule, 0, len(operatorRuleKeys))}
	for rows.Next() {
		item, err := scanOperatorTemplate(rows)
		if err != nil {
			return operatorTemplatePage{}, err
		}
		if len(page.Templates) == limit {
			page.Next = page.Templates[limit-1].Key
			break
		}
		page.Templates = append(page.Templates, item)
	}
	for _, key := range operatorRuleKeys {
		if minimum := operatorRules[key]; minimum != Admin {
			page.Rules = append(page.Rules, operatorRule{Key: key, Minimum: minimum})
		}
	}
	return page, rows.Err()
}

func (s *Store) saveOperatorTemplate(ctx context.Context, actor Identity, input operatorTemplate, create bool) (operatorTemplate, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.Description = strings.TrimSpace(input.Description)
	if !ValidKey(input.Key, 48) || !validName(input.Name) || utf8.RuneCountInString(input.Description) > 256 ||
		input.Permissions == nil || len(input.Permissions) > len(operatorRules) ||
		create && input.Revision != "" || !create && !validOperatorID(input.Revision) {
		return operatorTemplate{}, ErrInvalid
	}
	seen := make(map[string]bool, len(input.Permissions))
	for _, key := range input.Permissions {
		role, valid := operatorRules[key]
		if !valid || role == Admin || seen[key] {
			return operatorTemplate{}, ErrInvalid
		}
		seen[key] = true
	}
	slices.Sort(input.Permissions)
	raw, err := json.Marshal(input.Permissions)
	if err != nil {
		return operatorTemplate{}, err
	}
	previous := input.Revision
	input.Revision = rand.Text()
	return InTx(ctx, s, func(tx *sql.Tx) (operatorTemplate, error) {
		var err error
		action := "create_operator_acl"
		if create {
			_, err = tx.ExecContext(ctx, `INSERT INTO operator_acl_templates (`+operatorTemplateColumns+`) VALUES ($1, $2, $3, $4, $5)`,
				input.Key, input.Name, input.Description, raw, input.Revision)
			err = DuplicateRecord(err)
		} else {
			action = "update_operator_acl"
			err = lockOperatorTemplate(ctx, tx, input.Key, previous)
			if err == nil {
				_, err = tx.ExecContext(ctx, `UPDATE operator_acl_templates SET name = $1, description = $2, permissions = $3, revision = $4
					WHERE template_key = $5`, input.Name, input.Description, raw, input.Revision, input.Key)
			}
		}
		if err != nil {
			return operatorTemplate{}, err
		}
		return input, writeCompletedAudit(ctx, tx, actor.ID, action, input.Key, input)
	})
}

func lockOperatorTemplate(ctx context.Context, tx *sql.Tx, key, expected string) error {
	var revision string
	err := tx.QueryRowContext(ctx, "SELECT revision FROM operator_acl_templates WHERE template_key = $1 FOR UPDATE", key).Scan(&revision)
	if IsMissing(err) {
		return ErrNotFound
	}
	if err == nil && revision != expected {
		return ErrConflict
	}
	return err
}

func (s *Store) deleteOperatorTemplate(ctx context.Context, actor Identity, key, revision string) error {
	if !ValidKey(key, 48) || !validOperatorID(revision) {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockOperatorTemplate(ctx, tx, key, revision); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM operator_acl_templates WHERE template_key = $1", key); err != nil {
			if SQLState(err) == "23503" {
				return struct{}{}, ErrConflict
			}
			return struct{}{}, err
		}
		return struct{}{}, writeCompletedAudit(ctx, tx, actor.ID, "delete_operator_acl", key, map[string]string{"revision": revision})
	})
	return err
}

func (s *Store) assignOperatorTemplate(ctx context.Context, actor Identity, target, previous, next string) error {
	if !ValidKey(target, 64) || previous != "" && !ValidKey(previous, 48) || next != "" && !ValidKey(next, 48) {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := canManageAccount(ctx, tx, actor, target); err != nil {
			return struct{}{}, err
		}
		var role Role
		var current string
		if err := tx.QueryRowContext(ctx, `SELECT role, COALESCE(operator_acl_key, '') FROM accounts WHERE id = $1`, target).
			Scan(&role, &current); err != nil {
			return struct{}{}, err
		}
		if roleLevel(role) < roleLevel(Moderator) && next != "" {
			return struct{}{}, ErrForbidden
		}
		if current != previous {
			return struct{}{}, ErrConflict
		}
		if current == next {
			return struct{}{}, nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET operator_acl_key = NULLIF($1, '') WHERE id = $2`, next, target); err != nil {
			if SQLState(err) == "23503" {
				return struct{}{}, ErrNotFound
			}
			return struct{}{}, err
		}
		return struct{}{}, writeCompletedAudit(ctx, tx, actor.ID, "assign_operator_acl", target,
			map[string]string{"previous": previous, "template": next})
	})
	return err
}
