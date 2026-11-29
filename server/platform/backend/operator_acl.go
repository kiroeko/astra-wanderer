package backend

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func requireOperatorPermissions(ctx context.Context, tx *sql.Tx, actor Identity, permissions ...string) error {
	return staff.RequireTx(ctx, tx, actor, permissions...)
}

func (s *Store) saveOperatorTemplate(ctx context.Context, actor Identity, input staff.Template, create bool) (staff.Template, error) {
	action := "update_operator_acl"
	if create {
		action = "create_operator_acl"
	}
	return InTx(ctx, s, func(tx *sql.Tx) (staff.Template, error) {
		result, err := staff.SaveTemplateTx(ctx, tx, input, create)
		if err != nil {
			return staff.Template{}, err
		}
		return result, writeCompletedAudit(ctx, tx, actor.ID, action, result.Key, result)
	})
}

func (s *Store) deleteOperatorTemplate(ctx context.Context, actor Identity, key, revision string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := staff.DeleteTemplateTx(ctx, tx, key, revision); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writeCompletedAudit(ctx, tx, actor.ID, "delete_operator_acl", key, map[string]string{"revision": revision})
	})
	return err
}

func (s *Store) assignOperatorTemplate(ctx context.Context, actor Identity, target, previous, next string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		changed, err := staff.AssignTemplateTx(ctx, tx, actor, target, previous, next)
		if err != nil || !changed {
			return struct{}{}, err
		}
		return struct{}{}, writeCompletedAudit(ctx, tx, actor.ID, "assign_operator_acl", target,
			map[string]string{"previous": previous, "template": next})
	})
	return err
}
