package multiupdate

import (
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

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/updates"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
)

const maxMultiUpdateOperations = 64

type AccountDisplayNameUpdate struct {
	AccountID   string
	DisplayName string
}

type WalletUpdate struct {
	CharacterID string `json:"character_id"`
	Currency    string `json:"currency"`
	Delta       int64  `json:"delta"`
}

type Request struct {
	RequestKey string
	Profiles   []AccountDisplayNameUpdate
	Writes     []storage.StorageWriteRequest
	Deletes    []storage.StorageDeleteRequest
	Wallets    []WalletUpdate
}

type StorageWriteReceipt struct {
	storage.StorageObjectRef
	Revision string `json:"revision"`
}

type Result struct {
	Writes  []StorageWriteReceipt `json:"writes"`
	Wallets []assets.WalletChange `json:"wallets"`
}

type multiUpdateReceipt struct {
	FormatVersion uint32 `json:"format_version"`
	Result        Result `json:"result"`
}

type multiUpdatePlan struct {
	request           Request
	targets           []storage.BatchTarget
	writes            []storage.PreparedWrite
	sharedAccounts    []string
	exclusiveAccounts []string
	characters        []string
	wallets           map[string]assets.WalletAmounts
	digest            [sha256.Size]byte
}

// Apply applies authorized profile, versioned storage, and wallet changes
// together with their indices, ledger entries and idempotency receipt. It is
// intended for trusted platform callers that already authorized every target.
// RequestKey is stable across attempts and unique to this operation. Reusing
// it with the same changes returns the original committed receipts.
func Apply(ctx context.Context, db *sql.DB, currency string, request Request) (Result, error) {
	if db == nil || !assets.ValidCurrency(currency) {
		return Result{}, postgres.ErrInvalid
	}
	plan, err := planMultiUpdate(request)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// A completed retry returns its original receipt even if a collection's
	// validation policy has changed. Validators run before taking write locks.
	result, complete, err := plan.readReceipt(ctx, db)
	if err != nil || complete {
		return result, err
	}
	plan.writes = make([]storage.PreparedWrite, len(plan.request.Writes))
	for i, write := range plan.request.Writes {
		prepared, err := storage.PrepareWrite(write)
		if err != nil {
			return Result{}, err
		}
		plan.writes[i] = prepared
	}
	for attempt := 0; ; attempt++ {
		result, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (Result, error) {
			return plan.apply(ctx, tx, currency)
		})
		state := postgres.SQLState(err)
		if attempt == 2 || (state != "40P01" && state != "40001") {
			return result, err
		}
		// PostgreSQL rejected this transaction before it could commit.
		// Other failures can hide a successful COMMIT, so return them.
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 5 * time.Millisecond):
		}
	}
}

func planMultiUpdate(request Request) (multiUpdatePlan, error) {
	size := len(request.Profiles) + len(request.Writes) + len(request.Deletes) + len(request.Wallets)
	if !keys.Valid(request.RequestKey, 96) || size == 0 || size > maxMultiUpdateOperations {
		return multiUpdatePlan{}, postgres.ErrInvalid
	}
	plan := multiUpdatePlan{
		request: request,
		targets: make([]storage.BatchTarget, 0, len(request.Writes)+len(request.Deletes)),
		wallets: make(map[string]assets.WalletAmounts),
	}
	accounts := make(map[string]bool, len(request.Profiles))
	plan.request.Profiles = slices.Clone(request.Profiles)
	for i, profile := range plan.request.Profiles {
		profile.DisplayName = strings.TrimSpace(profile.DisplayName)
		if !keys.Valid(profile.AccountID, 64) || !keys.ValidDisplayName(profile.DisplayName) || accounts[profile.AccountID] {
			return multiUpdatePlan{}, postgres.ErrInvalid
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
		if !keys.Valid(change.CharacterID, 64) || !assets.ValidCurrency(change.Currency) ||
			change.Delta == 0 || change.Delta < -assets.MaxWalletBalance || change.Delta > assets.MaxWalletBalance {
			return multiUpdatePlan{}, postgres.ErrInvalid
		}
		wallet := plan.wallets[change.CharacterID]
		if wallet == nil {
			wallet = make(assets.WalletAmounts)
			plan.wallets[change.CharacterID] = wallet
			plan.characters = append(plan.characters, change.CharacterID)
		}
		if _, duplicate := wallet[change.Currency]; duplicate {
			return multiUpdatePlan{}, postgres.ErrInvalid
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
		storage.StorageObjectRef
		Revision string
		Value    json.RawMessage
		Policy   *storage.StoragePolicy `json:"policy,omitempty"`
	}
	for i, write := range request.Writes {
		if !storage.ValidWrite(write) {
			return postgres.ErrInvalid
		}
		ref := write.ObjectRef()
		plan.targets = append(plan.targets, storage.BatchTarget{Ref: ref, InputIndex: i})
		if write.Owner == storage.SystemStorageOwner {
			continue
		}
		if write.Revision == "" {
			plan.exclusiveAccounts = append(plan.exclusiveAccounts, write.Owner)
		} else {
			plan.sharedAccounts = append(plan.sharedAccounts, write.Owner)
		}
	}
	for i, deletion := range request.Deletes {
		if !storage.ValidRevision(deletion.Revision) {
			return postgres.ErrInvalid
		}
		plan.targets = append(plan.targets, storage.BatchTarget{Ref: deletion.StorageObjectRef, InputIndex: len(request.Writes) + i})
		if deletion.Owner != storage.SystemStorageOwner {
			plan.sharedAccounts = append(plan.sharedAccounts, deletion.Owner)
		}
	}
	if err := storage.SortTargets(plan.targets); err != nil {
		return err
	}
	writes := make([]writePayload, 0, len(request.Writes))
	deletes := make([]storage.StorageDeleteRequest, 0, len(request.Deletes))
	for _, target := range plan.targets {
		if i := target.InputIndex; i < len(request.Writes) {
			write := request.Writes[i]
			writes = append(writes, writePayload{StorageObjectRef: target.Ref, Revision: write.Revision, Value: write.Value, Policy: write.Policy})
		} else {
			deletes = append(deletes, request.Deletes[i-len(request.Writes)])
		}
	}
	payload, err := json.Marshal(struct {
		Profiles []AccountDisplayNameUpdate     `json:"profiles,omitempty"`
		Writes   []writePayload                 `json:"writes,omitempty"`
		Deletes  []storage.StorageDeleteRequest `json:"deletes,omitempty"`
		Wallets  []WalletUpdate                 `json:"wallets,omitempty"`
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

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (plan multiUpdatePlan) readReceipt(ctx context.Context, query rowQuery) (Result, bool, error) {
	raw, err := updates.ReadReceipt(ctx, query, plan.request.RequestKey, plan.digest)
	if err != nil || raw == nil {
		return Result{}, false, err
	}
	result, err := decodeReceipt(raw)
	return result, true, err
}

func decodeReceipt(raw json.RawMessage) (Result, error) {
	var receipt multiUpdateReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return Result{}, err
	}
	if receipt.FormatVersion != 1 {
		return Result{}, errors.New("unsupported multi update receipt format")
	}
	return receipt.Result, nil
}

func (plan multiUpdatePlan) apply(ctx context.Context, tx *sql.Tx, currency string) (Result, error) {
	objects, writers, err := plan.lockTargets(ctx, tx)
	if err != nil {
		// A completed batch can outlive the targets it updated.
		if errors.Is(err, postgres.ErrNotFound) {
			result, complete, receiptErr := plan.readReceipt(ctx, tx)
			if receiptErr != nil || complete {
				return result, receiptErr
			}
		}
		return Result{}, err
	}
	raw, err := updates.ApplyTx(ctx, tx, plan.request.RequestKey, plan.digest, func() (json.RawMessage, error) {
		result, err := plan.applyChanges(ctx, tx, currency, objects, writers)
		if err != nil {
			return nil, err
		}
		return json.Marshal(multiUpdateReceipt{FormatVersion: 1, Result: result})
	})
	if err != nil {
		return Result{}, err
	}
	return decodeReceipt(raw)
}

func (plan multiUpdatePlan) applyChanges(ctx context.Context, tx *sql.Tx, currency string, objects storage.BatchWriter, writers assets.LockedCharacters) (Result, error) {
	request := plan.request
	var result Result
	for _, profile := range request.Profiles {
		if _, err := identity.SetDisplayNameTx(ctx, tx, profile.AccountID, profile.DisplayName); err != nil {
			return Result{}, err
		}
	}
	result.Writes = make([]StorageWriteReceipt, 0, len(request.Writes))
	for _, target := range plan.targets {
		i := target.InputIndex
		if i >= len(request.Writes) {
			if err := objects.Delete(ctx, request.Deletes[i-len(request.Writes)]); err != nil {
				return Result{}, err
			}
			continue
		}
		object, err := objects.Put(ctx, plan.writes[i])
		if err != nil {
			return Result{}, err
		}
		result.Writes = append(result.Writes, StorageWriteReceipt{StorageObjectRef: target.Ref, Revision: object.Revision})
	}
	result.Wallets = make([]assets.WalletChange, 0, len(request.Wallets))
	for _, character := range plan.characters {
		changes, err := writers.For(character).AdjustWallet(ctx, currency, updates.LedgerSource, request.RequestKey, plan.wallets[character])
		if err != nil {
			return Result{}, economyapp.AssetError(err)
		}
		result.Wallets = append(result.Wallets, changes...)
	}
	return result, nil
}

func (plan multiUpdatePlan) lockTargets(ctx context.Context, tx *sql.Tx) (storage.BatchWriter, assets.LockedCharacters, error) {
	objects, err := storage.LockBatchTx(ctx, tx, plan.targets)
	if err != nil {
		return storage.BatchWriter{}, assets.LockedCharacters{}, err
	}
	owners, err := economyapp.CharacterOwners(ctx, tx, plan.characters)
	if err != nil {
		return storage.BatchWriter{}, assets.LockedCharacters{}, err
	}
	if err := economyapp.LockAccounts(ctx, tx, owners, plan.sharedAccounts, plan.exclusiveAccounts); err != nil {
		return storage.BatchWriter{}, assets.LockedCharacters{}, err
	}
	if err := identity.RequireActiveTx(ctx, tx, slices.Concat(plan.sharedAccounts, slices.Collect(maps.Values(owners)))); err != nil {
		return storage.BatchWriter{}, assets.LockedCharacters{}, err
	}
	writers, err := assets.LockCharactersTx(ctx, tx, plan.characters)
	return objects, writers, err
}
