package backend

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
)

const (
	maxMultiUpdateOperations = 64
	multiUpdateSource        = "multi-update"
)

type AccountDisplayNameUpdate struct {
	AccountID   string
	DisplayName string
}

type WalletUpdate struct {
	CharacterID string `json:"character_id"`
	Currency    string `json:"currency"`
	Delta       int64  `json:"delta"`
}

type MultiUpdateRequest struct {
	RequestKey string
	Profiles   []AccountDisplayNameUpdate
	Writes     []StorageWriteRequest
	Deletes    []StorageDeleteRequest
	Wallets    []WalletUpdate
}

type StorageWriteReceipt struct {
	StorageObjectRef
	Revision string `json:"revision"`
}

type MultiUpdateResult struct {
	Writes  []StorageWriteReceipt `json:"writes"`
	Wallets []WalletChange        `json:"wallets"`
}

type multiUpdateReceipt struct {
	FormatVersion uint32            `json:"format_version"`
	Result        MultiUpdateResult `json:"result"`
}

type multiUpdatePlan struct {
	request           MultiUpdateRequest
	targets           []storageBatchTarget
	sharedAccounts    []string
	exclusiveAccounts []string
	characters        []string
	wallets           map[string]WalletAmounts
	digest            [sha256.Size]byte
}

// MultiUpdate applies authorized profile, versioned storage, and wallet changes
// together with their indices, ledger entries and idempotency receipt. It is
// intended for trusted platform callers that already authorized every target.
// RequestKey is stable across attempts and unique to this operation. Reusing
// it with the same changes returns the original committed receipts.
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
		state := SQLState(err)
		if attempt == 2 || (state != "40P01" && state != "40001") {
			return result, err
		}
		// PostgreSQL rejected this transaction before it could commit.
		// Other failures can hide a successful COMMIT, so return them.
		select {
		case <-ctx.Done():
			return MultiUpdateResult{}, ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 5 * time.Millisecond):
		}
	}
}

func planMultiUpdate(request MultiUpdateRequest) (multiUpdatePlan, error) {
	size := len(request.Profiles) + len(request.Writes) + len(request.Deletes) + len(request.Wallets)
	if !ValidKey(request.RequestKey, 96) || size == 0 || size > maxMultiUpdateOperations {
		return multiUpdatePlan{}, ErrInvalid
	}
	plan := multiUpdatePlan{
		request: request,
		targets: make([]storageBatchTarget, 0, len(request.Writes)+len(request.Deletes)),
		wallets: make(map[string]WalletAmounts),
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
		plan.exclusiveAccounts = append(plan.exclusiveAccounts, profile.AccountID)
	}
	slices.SortFunc(plan.request.Profiles, func(a, b AccountDisplayNameUpdate) int {
		return cmp.Compare(a.AccountID, b.AccountID)
	})
	plan.request.Wallets = slices.Clone(request.Wallets)
	for _, change := range plan.request.Wallets {
		if !ValidKey(change.CharacterID, 64) || !validCurrencyKey(change.Currency) ||
			change.Delta == 0 || change.Delta < -maxWalletBalance || change.Delta > maxWalletBalance {
			return multiUpdatePlan{}, ErrInvalid
		}
		wallet := plan.wallets[change.CharacterID]
		if wallet == nil {
			wallet = make(WalletAmounts)
			plan.wallets[change.CharacterID] = wallet
			plan.characters = append(plan.characters, change.CharacterID)
		}
		if _, duplicate := wallet[change.Currency]; duplicate {
			return multiUpdatePlan{}, ErrInvalid
		}
		wallet[change.Currency] = change.Delta
	}
	slices.Sort(plan.characters)
	slices.SortFunc(plan.request.Wallets, func(a, b WalletUpdate) int {
		return cmp.Or(cmp.Compare(a.CharacterID, b.CharacterID), cmp.Compare(a.Currency, b.Currency))
	})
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
	for i, write := range request.Writes {
		if !storage.ValidWrite(write) {
			return ErrInvalid
		}
		ref := write.ObjectRef()
		plan.targets = append(plan.targets, storageBatchTarget{Ref: ref, InputIndex: i})
		if write.Owner == SystemStorageOwner {
			continue
		}
		if write.Revision == "" {
			plan.exclusiveAccounts = append(plan.exclusiveAccounts, write.Owner)
		} else {
			plan.sharedAccounts = append(plan.sharedAccounts, write.Owner)
		}
	}
	for i, deletion := range request.Deletes {
		if !validObjectRevision(deletion.Revision) {
			return ErrInvalid
		}
		plan.targets = append(plan.targets, storageBatchTarget{Ref: deletion.StorageObjectRef, InputIndex: len(request.Writes) + i})
		if deletion.Owner != SystemStorageOwner {
			plan.sharedAccounts = append(plan.sharedAccounts, deletion.Owner)
		}
	}
	if err := storage.SortTargets(plan.targets); err != nil {
		return err
	}
	writes := make([]writePayload, 0, len(request.Writes))
	deletes := make([]StorageDeleteRequest, 0, len(request.Deletes))
	for _, target := range plan.targets {
		if i := target.InputIndex; i < len(request.Writes) {
			write := request.Writes[i]
			writes = append(writes, writePayload{StorageObjectRef: target.Ref, Revision: write.Revision, Value: write.Value, Policy: write.Policy})
		} else {
			deletes = append(deletes, request.Deletes[i-len(request.Writes)])
		}
	}
	payload, err := json.Marshal(struct {
		Profiles []AccountDisplayNameUpdate `json:"profiles,omitempty"`
		Writes   []writePayload             `json:"writes,omitempty"`
		Deletes  []StorageDeleteRequest     `json:"deletes,omitempty"`
		Wallets  []WalletUpdate             `json:"wallets,omitempty"`
	}{
		Profiles: request.Profiles, Writes: writes,
		Deletes: deletes, Wallets: request.Wallets,
	})
	if err != nil {
		return err
	}
	plan.digest = sha256.Sum256(payload)
	return nil
}

func (plan multiUpdatePlan) readReceipt(ctx context.Context, query rowQuery) (MultiUpdateResult, bool, error) {
	var digest, raw []byte
	err := query.QueryRowContext(ctx, `SELECT payload_hash, response_data FROM multi_update_receipts WHERE request_key = $1`,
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
	if err := plan.lockTargets(ctx, tx); err != nil {
		// The completed batch may have committed just before its target was
		// purged. Return the scrubbed receipt even if the account is gone.
		if errors.Is(err, ErrNotFound) {
			result, complete, receiptErr := plan.readReceipt(ctx, tx)
			if receiptErr != nil || complete {
				return result, receiptErr
			}
		}
		return MultiUpdateResult{}, err
	}
	// The claim and response commit together. Concurrent calls for this key
	// wait behind the same row and then read the completed response. Account
	// deletion uses the same account-before-receipt order when scrubbing.
	_, err := tx.ExecContext(ctx, `INSERT INTO multi_update_receipts (request_key, payload_hash) VALUES ($1, $2)
		ON CONFLICT (request_key) DO UPDATE SET request_key = EXCLUDED.request_key`, request.RequestKey, plan.digest[:])
	if err != nil {
		return MultiUpdateResult{}, err
	}
	result, complete, err := plan.readReceipt(ctx, tx)
	if err != nil || complete {
		return result, err
	}
	for _, profile := range request.Profiles {
		if _, err := writeAccountDisplayName(ctx, tx, profile.AccountID, profile.DisplayName); err != nil {
			return MultiUpdateResult{}, err
		}
	}
	result.Writes = make([]StorageWriteReceipt, 0, len(request.Writes))
	for _, target := range plan.targets {
		i := target.InputIndex
		if i >= len(request.Writes) {
			if err := storage.DeleteObjectTx(ctx, tx, request.Deletes[i-len(request.Writes)]); err != nil {
				return MultiUpdateResult{}, err
			}
			continue
		}
		object, err := storage.PutObjectTx(ctx, tx, request.Writes[i])
		if err != nil {
			return MultiUpdateResult{}, err
		}
		result.Writes = append(result.Writes, StorageWriteReceipt{StorageObjectRef: target.Ref, Revision: object.Revision})
	}
	result.Wallets = make([]WalletChange, 0, len(request.Wallets))
	for _, character := range plan.characters {
		changes, err := applyWalletAndRecord(ctx, tx, character, multiUpdateSource, request.RequestKey, plan.wallets[character])
		if err != nil {
			return MultiUpdateResult{}, err
		}
		result.Wallets = append(result.Wallets, changes...)
	}
	payload, err := json.Marshal(multiUpdateReceipt{FormatVersion: 1, Result: result})
	if err != nil {
		return MultiUpdateResult{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE multi_update_receipts SET response_data = $1 WHERE request_key = $2`, payload, request.RequestKey)
	return result, err
}

func (plan multiUpdatePlan) lockTargets(ctx context.Context, tx *sql.Tx) error {
	if err := storage.LockBatchTx(ctx, tx, plan.targets); err != nil {
		return err
	}
	owners, err := economyapp.CharacterOwners(ctx, tx, plan.characters)
	if err != nil {
		return err
	}
	if err := economyapp.LockAccounts(ctx, tx, owners, plan.sharedAccounts, plan.exclusiveAccounts); err != nil {
		return err
	}
	// Shared economy locks also serve durable gameplay delivery during account
	// deletion. A new explicit batch must target accounts that are still live.
	if accounts := slices.Concat(plan.sharedAccounts, slices.Collect(maps.Values(owners))); len(accounts) > 0 {
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts
			WHERE id = ANY($1::varchar[]) AND deletion_requested_at IS NOT NULL)`, accounts).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return ErrNotFound
		}
	}
	return economyapp.LockCharacters(ctx, tx, plan.characters)
}
