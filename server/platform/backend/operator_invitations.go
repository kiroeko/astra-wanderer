package backend

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func (s *Store) inviteOperator(ctx context.Context, actor Identity, input staff.InvitationInput) (staff.InvitationGrant, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (staff.InvitationGrant, error) {
		grant, err := staff.IssueInvitationTx(ctx, tx, actor.ID, input)
		if err != nil {
			return staff.InvitationGrant{}, err
		}
		invite := grant.Invitation
		return grant, writeCompletedAudit(ctx, tx, actor.ID, "invite_operator", invite.ID, invite)
	})
}

func (s *Store) redeemOperatorInvitation(ctx context.Context, code, password string, factors bool) error {
	return staff.RedeemInvitation(ctx, s.db, s.passwords, code, password, factors,
		func(ctx context.Context, tx *sql.Tx, invitation, account string) error {
			return writeCompletedAudit(ctx, tx, account, "redeem_operator_invitation", invitation, map[string]string{"account_id": account})
		})
}

func (s *Store) revokeOperatorInvitation(ctx context.Context, actor Identity, id string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := staff.RevokeInvitationTx(ctx, tx, id); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writeCompletedAudit(ctx, tx, actor.ID, "revoke_operator_invitation", id, struct{}{})
	})
	return err
}
