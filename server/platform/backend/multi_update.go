package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

const (
	maxMultiUpdateOperations = 64
	maxWalletGold            = 1_000_000_000_000
	multiUpdateSource        = "multi-update"
)

type AccountDisplayNameUpdate struct {
	AccountID   string
	DisplayName string
}

type GoldWalletUpdate struct {
	CharacterID string
	Delta       int64
}

type MultiUpdateRequest struct {
	RequestKey string
	Profiles   []AccountDisplayNameUpdate
	Writes     []StorageWriteRequest
	Deletes    []StorageDeleteRequest
	Gold       []GoldWalletUpdate
}

type StorageWriteReceipt struct {
	StorageObjectRef
	Revision string `json:"revision"`
}

type GoldWalletChange struct {
	CharacterID string `json:"character_id"`
	Previous    int64  `json:"previous"`
	Current     int64  `json:"current"`
}

type MultiUpdateResult struct {
	Writes []StorageWriteReceipt `json:"writes"`
	Gold   []GoldWalletChange    `json:"gold"`
}

type multiUpdateReceipt struct {
	FormatVersion uint32            `json:"format_version"`
	Result        MultiUpdateResult `json:"result"`
}

type multiUpdatePlan struct {
	request       MultiUpdateRequest
	targets       []storageBatchTarget
	accountWrites []string
	characters    []string
	digest        [sha256.Size]byte
}

// MultiUpdate applies authorized profile, versioned storage, and gold changes
// together with their indices, ledger entries and idempotency receipt. It is
// intended for trusted platform callers that already authorized every target.
// RequestKey is stable across attempts and unique to this operation. Reusing
// it with the same ordered changes returns the original committed receipts.
func (s *Store) MultiUpdate(ctx context.Context, request MultiUpdateRequest) (MultiUpdateResult, error) {
	plan, err := planMultiUpdate(request)
	if err != nil {
		return MultiUpdateResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// A completed retry returns its original receipt even if a collection's
	// validation policy has changed. Validators run before taking write locks.
	result, complete, err := plan.readReceipt(ctx, s.db)
	if err != nil || complete {
		return result, err
	}
	for _, write := range plan.request.Writes {
		if write.Collection.Validate != nil {
			if err := write.Collection.Validate(write.Value); err != nil {
				return MultiUpdateResult{}, err
			}
		}
	}
	for attempt := 0; ; attempt++ {
		result, err := InTx(ctx, s, func(tx *sql.Tx) (MultiUpdateResult, error) {
			return plan.apply(ctx, tx)
		})
		var rejected *mysql.MySQLError
		if attempt == 2 || !errors.As(err, &rejected) || rejected.Number != 1213 {
			return result, err
		}
		// MySQL rolled back this transaction after detecting a deadlock.
		// Other failures can hide a successful COMMIT, so return them.
		select {
		case <-ctx.Done():
			return MultiUpdateResult{}, ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 5 * time.Millisecond):
		}
	}
}

func planMultiUpdate(request MultiUpdateRequest) (multiUpdatePlan, error) {
	size := len(request.Profiles) + len(request.Writes) + len(request.Deletes) + len(request.Gold)
	if !ValidKey(request.RequestKey, 96) || size == 0 || size > maxMultiUpdateOperations {
		return multiUpdatePlan{}, ErrInvalid
	}
	plan := multiUpdatePlan{
		request: request,
		targets: make([]storageBatchTarget, 0, len(request.Writes)+len(request.Deletes)),
	}
	accounts := make(map[string]bool, len(request.Profiles))
	plan.request.Profiles = slices.Clone(request.Profiles)
	for i, profile := range plan.request.Profiles {
		profile.DisplayName = strings.TrimSpace(profile.DisplayName)
		if !ValidKey(profile.AccountID, 64) || !validName(profile.DisplayName) || accounts[profile.AccountID] {
			return multiUpdatePlan{}, ErrInvalid
		}
		accounts[profile.AccountID] = true
		plan.request.Profiles[i] = profile
		plan.accountWrites = append(plan.accountWrites, profile.AccountID)
	}
	wallets := make(map[string]bool, len(request.Gold))
	for _, change := range request.Gold {
		if !ValidKey(change.CharacterID, 64) || change.Delta == 0 || change.Delta < -maxWalletGold ||
			change.Delta > maxWalletGold || wallets[change.CharacterID] {
			return multiUpdatePlan{}, ErrInvalid
		}
		wallets[change.CharacterID] = true
		plan.characters = append(plan.characters, change.CharacterID)
	}
	slices.Sort(plan.characters)
	if err := plan.prepareStorage(); err != nil {
		return multiUpdatePlan{}, err
	}
	return plan, nil
}

func (plan *multiUpdatePlan) prepareStorage() error {
	request := plan.request
	type writePayload struct {
		StorageObjectRef
		Revision string
		Value    json.RawMessage
		Policy   *StoragePolicy `json:"policy,omitempty"`
	}
	writes := make([]writePayload, len(request.Writes))
	for i, write := range request.Writes {
		if !validStorageWrite(write) {
			return ErrInvalid
		}
		ref := write.objectRef()
		plan.targets = append(plan.targets, storageBatchTarget{ref: ref, inputIndex: i})
		writes[i] = writePayload{StorageObjectRef: ref, Revision: write.Revision, Value: write.Value, Policy: write.Policy}
		if write.Revision == "" {
			plan.accountWrites = append(plan.accountWrites, write.Owner)
		}
	}
	for i, deletion := range request.Deletes {
		if !validObjectRevision(deletion.Revision) {
			return ErrInvalid
		}
		plan.targets = append(plan.targets, storageBatchTarget{ref: deletion.StorageObjectRef, inputIndex: len(writes) + i})
	}
	if err := sortStorageTargets(plan.targets); err != nil {
		return err
	}
	payload, err := json.Marshal(struct {
		Profiles []AccountDisplayNameUpdate `json:"profiles,omitempty"`
		Writes   []writePayload             `json:"writes,omitempty"`
		Deletes  []StorageDeleteRequest     `json:"deletes,omitempty"`
		Gold     []GoldWalletUpdate         `json:"gold,omitempty"`
	}{
		Profiles: request.Profiles, Writes: writes,
		Deletes: request.Deletes, Gold: request.Gold,
	})
	if err != nil {
		return err
	}
	plan.digest = sha256.Sum256(payload)
	return nil
}

func (plan multiUpdatePlan) readReceipt(ctx context.Context, query rowQuery) (MultiUpdateResult, bool, error) {
	var digest, raw []byte
	err := query.QueryRowContext(ctx, `SELECT payload_hash, response_data FROM multi_update_receipts WHERE request_key = ?`,
		plan.request.RequestKey).Scan(&digest, &raw)
	if IsMissing(err) {
		return MultiUpdateResult{}, false, nil
	}
	if err != nil {
		return MultiUpdateResult{}, false, err
	}
	if !bytes.Equal(digest, plan.digest[:]) {
		return MultiUpdateResult{}, false, ErrConflict
	}
	if raw == nil {
		return MultiUpdateResult{}, false, nil
	}
	var receipt multiUpdateReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return MultiUpdateResult{}, false, err
	}
	if receipt.FormatVersion != 1 {
		return MultiUpdateResult{}, false, errors.New("unsupported multi update receipt format")
	}
	return receipt.Result, true, nil
}

func (plan multiUpdatePlan) apply(ctx context.Context, tx *sql.Tx) (MultiUpdateResult, error) {
	request := plan.request
	// The claim and response commit together. Concurrent calls for this key
	// wait behind the same row and then read the completed response.
	_, err := tx.ExecContext(ctx, `INSERT INTO multi_update_receipts (request_key, payload_hash) VALUES (?, ?)
		ON DUPLICATE KEY UPDATE request_key = request_key`, request.RequestKey, plan.digest[:])
	if err != nil {
		return MultiUpdateResult{}, err
	}
	result, complete, err := plan.readReceipt(ctx, tx)
	if err != nil || complete {
		return result, err
	}
	if err := lockStorageBatch(ctx, tx, plan.targets); err != nil {
		return MultiUpdateResult{}, err
	}
	owners, err := characterOwners(ctx, tx, plan.characters)
	if err != nil {
		return MultiUpdateResult{}, err
	}
	if err := lockEconomyAccounts(ctx, tx, owners, nil, plan.accountWrites); err != nil {
		return MultiUpdateResult{}, err
	}
	if err := lockCharacters(ctx, tx, plan.characters); err != nil {
		return MultiUpdateResult{}, err
	}
	for _, profile := range request.Profiles {
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET display_name = ? WHERE id = ?`,
			profile.DisplayName, profile.AccountID); err != nil {
			return MultiUpdateResult{}, err
		}
	}
	result.Writes = make([]StorageWriteReceipt, len(request.Writes))
	for _, target := range plan.targets {
		i := target.inputIndex
		if i >= len(request.Writes) {
			if err := deleteStorageObject(ctx, tx, request.Deletes[i-len(request.Writes)]); err != nil {
				return MultiUpdateResult{}, err
			}
			continue
		}
		object, err := putStorageObject(ctx, tx, request.Writes[i])
		if err != nil {
			return MultiUpdateResult{}, err
		}
		result.Writes[i] = StorageWriteReceipt{StorageObjectRef: target.ref, Revision: object.Revision}
	}
	result.Gold = make([]GoldWalletChange, 0, len(request.Gold))
	for _, change := range request.Gold {
		gold, err := applyMultiUpdateGold(ctx, tx, request.RequestKey, change)
		if err != nil {
			return MultiUpdateResult{}, err
		}
		result.Gold = append(result.Gold, gold)
	}
	payload, err := json.Marshal(multiUpdateReceipt{FormatVersion: 1, Result: result})
	if err != nil {
		return MultiUpdateResult{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE multi_update_receipts SET response_data = ? WHERE request_key = ?`, payload, request.RequestKey)
	return result, err
}

func applyMultiUpdateGold(ctx context.Context, tx *sql.Tx, request string, change GoldWalletUpdate) (GoldWalletChange, error) {
	result := GoldWalletChange{CharacterID: change.CharacterID}
	err := tx.QueryRowContext(ctx, `SELECT gold FROM wallets WHERE character_id = ? FOR UPDATE`, change.CharacterID).Scan(&result.Previous)
	if err != nil && !IsMissing(err) {
		return GoldWalletChange{}, err
	}
	result.Current = result.Previous + change.Delta
	if result.Current < 0 || result.Current > maxWalletGold {
		return GoldWalletChange{}, ErrConflict
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO wallets (character_id, gold) VALUES (?, ?)
		ON DUPLICATE KEY UPDATE gold = ?`, change.CharacterID, result.Current, result.Current); err != nil {
		return GoldWalletChange{}, err
	}
	return result, RecordAssets(ctx, tx, change.CharacterID, multiUpdateSource, request, change.Delta, ItemStack{})
}
