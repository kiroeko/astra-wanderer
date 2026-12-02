package economy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

const ReconcilePermission = "characters.reconcile"

type ReconciliationReceipt struct {
	AccountID   string `json:"account_id"`
	CharacterID string `json:"character_id"`
	Adjusted    int    `json:"adjusted"`
}

func (s *Administration) InspectCharacter(ctx context.Context, actor identity.Identity, character string,
	evidence assets.ReconciliationEvidence) (assets.ReconciliationReport, error) {
	if !keys.Valid(character, 64) {
		return assets.ReconciliationReport{}, postgres.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return assets.ReconciliationReport{}, err
	}
	defer tx.Rollback()
	if err := staff.RequireTx(ctx, tx, actor, "characters.read"); err != nil {
		return assets.ReconciliationReport{}, err
	}
	owner, err := activeCharacterOwner(ctx, tx, character)
	if err != nil {
		return assets.ReconciliationReport{}, err
	}
	report, err := assets.ReadReconciliation(ctx, tx, owner, character, s.currency, evidence)
	if err != nil {
		return assets.ReconciliationReport{}, err
	}
	return report, tx.Commit()
}

func (s *Administration) InspectAccount(ctx context.Context, actor identity.Identity, account string,
	evidence assets.ReconciliationEvidence) ([]assets.ReconciliationReport, error) {
	if !keys.Valid(account, 64) {
		return nil, postgres.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := staff.RequireTx(ctx, tx, actor, "characters.read"); err != nil {
		return nil, err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL)`,
		account).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, postgres.ErrNotFound
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.id FROM characters c LEFT JOIN asset_backpacks b USING (account_id)
		WHERE c.account_id=$1 AND (b.character_id IS NULL OR b.character_id=c.id) ORDER BY c.id`, account)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	reports := make([]assets.ReconciliationReport, 0, len(ids))
	for _, character := range ids {
		report, err := assets.ReadReconciliation(ctx, tx, account, character, s.currency, evidence)
		if err != nil {
			return nil, err
		}
		reports = append(reports, report)
	}
	return reports, tx.Commit()
}

func (s *Administration) Reconcile(ctx context.Context, actor identity.Identity, access [32]byte, character, request, revision, reason string,
	evidence assets.ReconciliationEvidence) (ReconciliationReceipt, error) {
	digest, err := hex.DecodeString(revision)
	if !keys.Valid(character, 64) || err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != revision {
		return ReconciliationReceipt{}, postgres.ErrInvalid
	}
	var owner string
	var writer assets.Writer
	guard := func(tx *sql.Tx) error {
		var err error
		owner, err = activeCharacterOwner(ctx, tx, character)
		if err != nil {
			return err
		}
		if err := LockAccounts(ctx, tx, nil, nil, []string{actor.ID, owner}); err != nil {
			return err
		}
		if err := staff.RequireTx(ctx, tx, actor, ReconcilePermission); err != nil {
			return err
		}
		if err := identity.LockAccessSession(ctx, tx, actor, access); err != nil {
			return err
		}
		writer, err = assets.LockCharacterTx(ctx, tx, character)
		return err
	}
	details := struct {
		Revision    string                            `json:"revision"`
		Differences []assets.ReconciliationDifference `json:"differences,omitempty"`
	}{Revision: revision}
	return staff.RecordChangeWithFingerprint(ctx, s.db, actor, ReconcilePermission, request,
		"reconcile_character_assets", character, reason, &details, nil, nil, func(tx *sql.Tx) (ReconciliationReceipt, error) {
			differences, err := writer.Reconcile(ctx, owner, s.currency, revision, evidence)
			switch err {
			case assets.ErrReconciliationChanged:
				return ReconciliationReceipt{}, postgres.ErrConflict
			case nil:
				details.Differences = differences
				return ReconciliationReceipt{owner, character, len(differences)}, nil
			default:
				return ReconciliationReceipt{}, AssetError(err)
			}
		}, guard)
}
