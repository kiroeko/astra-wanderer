package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

const accountImportPermission = "accounts.import"
const maxAccountImportArchive = 40 << 20
const maxAccountImportRequest = maxAccountImportArchive + (16 << 10)

var errAccountImportTooLarge = &HTTPError{Status: http.StatusRequestEntityTooLarge, Code: "account_import_too_large",
	Message: "account archive exceeds the import size limit"}
var errAccountImportInvalid = &HTTPError{Status: http.StatusUnprocessableEntity, Code: "account_import_invalid",
	Message: "account archive contains invalid or unsupported data"}
var errAccountImportActive = &HTTPError{Status: http.StatusConflict, Code: "account_import_active",
	Message: "target account still owns a room, holds a seat or is in matchmaking"}

// AccountImportGamePlan is a validated project-owned part of the archive. The
// apply callback uses the same transaction and the mapped character IDs.
type AccountImportGamePlan struct {
	Sections []string
	Skipped  []string
	Apply    func(context.Context, *sql.Tx, string, map[string]string) error
}

type AccountImportGameData func(json.RawMessage, []string) (AccountImportGamePlan, error)

type operatorAccountImportInput struct {
	Archive          json.RawMessage `json:"archive"`
	Reason           string          `json:"reason"`
	ConfirmAccountID string          `json:"confirm_account_id,omitempty"`
	Email            string          `json:"email,omitempty"`
	Password         string          `json:"password,omitempty"`
}

type accountImportPreview struct {
	SourceAccount  string   `json:"source_account_id"`
	DisplayName    string   `json:"display_name"`
	Characters     int      `json:"characters"`
	StorageObjects int      `json:"storage_objects"`
	SaveSlots      int      `json:"save_slots"`
	Wallets        int      `json:"wallets"`
	Items          int      `json:"items"`
	GameSections   []string `json:"game_sections,omitempty"`
	Skipped        []string `json:"skipped"`
}

type operatorAccountImportReceipt struct {
	AccountID      string            `json:"account_id"`
	Characters     map[string]string `json:"characters"`
	StorageObjects int               `json:"storage_objects"`
	SaveSlots      int               `json:"save_slots"`
}

func (a *API) registerOperatorAccountImport(path string) {
	a.accountImportRoute("POST "+path+"/import/preview", a.previewOperatorAccountImport)
	a.accountImportRoute("POST "+path+"/import", a.importOperatorAccount)
	a.accountImportRoute("POST "+path+"/{account}/import", a.importOperatorAccount)
}

func (a *API) accountImportRoute(pattern string, handler accountEndpoint) {
	a.handleWithin(pattern, 45*time.Second, func(w http.ResponseWriter, r *http.Request) error {
		actor, err := a.authenticate(r, "operator")
		if err != nil {
			return err
		}
		if err := a.authorizeOperator(r.Context(), actor, accountImportPermission); err != nil {
			return err
		}
		if r.URL.RawQuery != "" {
			return ErrInvalid
		}
		select {
		case a.accountImports <- struct{}{}:
			defer func() { <-a.accountImports }()
		default:
			return errRateLimited
		}
		controller := http.NewResponseController(w)
		_ = controller.SetReadDeadline(time.Now().Add(35 * time.Second))
		_ = controller.SetWriteDeadline(time.Now().Add(45 * time.Second))
		return handler(w, r, actor)
	})
}

func readAccountImport(w http.ResponseWriter, r *http.Request, output any) error {
	if r.ContentLength > maxAccountImportRequest {
		return errAccountImportTooLarge
	}
	reader := json.NewDecoder(limitHTTPRequestBody(w, r, maxAccountImportRequest))
	reader.DisallowUnknownFields()
	err := reader.Decode(output)
	if err == nil {
		err = reader.Decode(new(any))
		if err == io.EOF {
			return nil
		}
	}
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		return errAccountImportTooLarge
	}
	return ErrInvalid
}

func (a *API) describeAccountImport(archive json.RawMessage) (accountImportPlan, AccountImportGamePlan, accountImportPreview, error) {
	var game AccountImportGamePlan
	if len(archive) > maxAccountImportArchive {
		return accountImportPlan{}, game, accountImportPreview{}, errAccountImportTooLarge
	}
	plan, err := a.prepareAccountImport(archive)
	if err != nil {
		return plan, game, accountImportPreview{}, errAccountImportInvalid
	}
	if len(plan.GameData) != 0 {
		if a.importGameData == nil {
			game.Skipped = []string{"game_data"}
		} else {
			ids := make([]string, len(plan.Characters))
			for i, character := range plan.Characters {
				ids[i] = character.ID
			}
			game, err = a.importGameData(plan.GameData, ids)
			if err != nil {
				return plan, game, accountImportPreview{}, errAccountImportInvalid
			}
		}
	}
	preview := accountImportPreview{
		SourceAccount: plan.SourceAccount, DisplayName: plan.DisplayName, Characters: len(plan.Characters),
		StorageObjects: len(plan.Storage), SaveSlots: len(plan.SaveSlots),
		GameSections: game.Sections,
		Skipped:      append(append([]string{}, plan.Skipped...), game.Skipped...),
	}
	for _, wallet := range plan.Wallets {
		preview.Wallets += len(wallet)
	}
	for _, items := range plan.Items {
		preview.Items += len(items)
	}
	return plan, game, preview, nil
}

func (a *API) previewOperatorAccountImport(w http.ResponseWriter, r *http.Request, _ Identity) error {
	var input struct {
		Archive json.RawMessage `json:"archive"`
	}
	if err := readAccountImport(w, r, &input); err != nil {
		return err
	}
	_, _, preview, err := a.describeAccountImport(input.Archive)
	return Respond(w, preview, err)
}

func (a *API) importOperatorAccount(w http.ResponseWriter, r *http.Request, actor Identity) error {
	target, key := r.PathValue("account"), r.Header.Get("Idempotency-Key")
	if !ValidKey(key, 96) || target != "" && !ValidKey(target, 64) {
		return ErrInvalid
	}
	if target == actor.ID {
		return ErrForbidden
	}
	var input operatorAccountImportInput
	if err := readAccountImport(w, r, &input); err != nil {
		return err
	}
	if !validOperatorReason(strings.TrimSpace(input.Reason)) {
		return ErrInvalid
	}
	if target == "" {
		email, valid := identity.NormalizeEmail(input.Email)
		if !valid || !validPassword(input.Password) || input.ConfirmAccountID != "" {
			return ErrInvalid
		}
		input.Email = email
	} else if input.ConfirmAccountID != target || input.Email != "" || input.Password != "" {
		return ErrInvalid
	}
	plan, game, preview, err := a.describeAccountImport(input.Archive)
	if err != nil {
		return err
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	access, valid := tokenHash(token)
	if !valid {
		return ErrUnauthorized
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	receipt, err := a.restoreOperatorAccount(ctx, actor, access, target, key, input, plan, game, preview)
	if errors.Is(err, ErrInvalid) {
		return errAccountImportInvalid
	}
	return Respond(w, receipt, err)
}

func (a *API) restoreOperatorAccount(ctx context.Context, actor Identity, access [32]byte, target, key string,
	input operatorAccountImportInput, plan accountImportPlan, game AccountImportGamePlan,
	preview accountImportPreview) (operatorAccountImportReceipt, error) {
	var empty operatorAccountImportReceipt
	var private []byte
	action, auditKey := "restore_player_account", target
	if target == "" {
		action, auditKey = "create_player_from_archive", "new-account"
		// Reuse with different credentials conflicts. The password is never
		// input to the audit or an unsalted stored request fingerprint.
		salt := sha256.Sum256([]byte("account-import:" + actor.ID + ":" + key))
		digest, err := a.store.passwords.Fingerprint(ctx, input.Password, salt)
		if err != nil {
			return empty, err
		}
		private = append(digest, []byte(input.Email)...)
	}
	hash := sha256.Sum256(input.Archive)
	audit := struct {
		SHA256     string `json:"archive_sha256"`
		Characters int    `json:"characters"`
		Objects    int    `json:"storage_objects"`
		SaveSlots  int    `json:"save_slots"`
	}{
		SHA256: hex.EncodeToString(hash[:]), Characters: preview.Characters,
		Objects: preview.StorageObjects, SaveSlots: preview.SaveSlots,
	}

	var lockedLocalRooms bool
	defer func() {
		if lockedLocalRooms {
			a.rooms.mu.Unlock()
			a.rooms.admitMu.Unlock()
		}
	}()
	guard := func(tx *sql.Tx) error {
		if err := lockAccountImportStorage(ctx, tx, a.collections); err != nil {
			return err
		}
		if target != "" {
			if err := matchmaking.LockAccountActivityTx(ctx, tx); err != nil {
				if errors.Is(err, matchmaking.ErrBusy) {
					return errRateLimited
				}
				return err
			}
			if a.rooms.directory == nil {
				// Standalone rooms have no directory seats. Use their existing
				// admission and creation gates until the transaction finishes.
				a.rooms.admitMu.Lock()
				a.rooms.mu.Lock()
				lockedLocalRooms = true
			}
			pair := orderedPair(actor.ID, target)
			if err := lockAccounts(ctx, tx, pair.first, pair.second); err != nil {
				return err
			}
		} else if err := lockAccounts(ctx, tx, actor.ID); err != nil {
			return err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, accountImportPermission); err != nil {
			return err
		}
		return lockAccessSession(ctx, tx, actor, access)
	}
	result, err := recordOperatorChangeWithFingerprint(ctx, a.store, actor, accountImportPermission, key, action, auditKey,
		input.Reason, audit, private, func(result operatorAccountImportReceipt) string { return result.AccountID },
		func(tx *sql.Tx) (operatorAccountImportReceipt, error) {
			account := target
			if account == "" {
				record, err := a.store.passwords.Record(ctx, input.Password)
				if err != nil {
					return empty, err
				}
				account = rand.Text()
				if err := identity.InsertAccount(ctx, tx, Account{ID: account, DisplayName: plan.DisplayName, Email: input.Email, Role: Player},
					record, "", false); err != nil {
					return empty, DuplicateRecord(err)
				}
			} else if err := a.checkAccountImportTarget(ctx, tx, account); err != nil {
				return empty, err
			}
			characters, err := applyAccountImport(ctx, tx, account, rand.Text(), plan)
			if err != nil {
				return empty, err
			}
			if game.Apply != nil {
				if err := game.Apply(ctx, tx, account, characters); err != nil {
					return empty, err
				}
			}
			return operatorAccountImportReceipt{
				AccountID: account, Characters: characters, StorageObjects: len(plan.Storage), SaveSlots: len(plan.SaveSlots),
			}, nil
		}, guard)
	if err == nil && result.AccountID == "" {
		return empty, ErrNotFound
	}
	return result, err
}

func (a *API) checkAccountImportTarget(ctx context.Context, tx *sql.Tx, account string) error {
	var role Role
	if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1`, account).Scan(&role); err != nil {
		return err
	}
	if role != Player {
		return ErrForbidden
	}
	if a.rooms.directory == nil {
		if a.rooms.creatingOwner == account {
			return errAccountImportActive
		}
		for _, placed := range a.rooms.placementSnapshot() {
			if placed.account == account {
				return errAccountImportActive
			}
		}
		for _, room := range a.rooms.items {
			if room.owner == account && !room.room.Closed() {
				return errAccountImportActive
			}
		}
	}
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM hosted_rooms r WHERE `+accountRoomFootprint+`)`,
		account).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return errAccountImportActive
	}
	busy, err := matchmaking.HasPendingAccountActivityTx(ctx, tx, account)
	if err != nil {
		return err
	}
	if busy {
		return errAccountImportActive
	}
	return checkAccountImportStorage(ctx, tx, account, a.collections)
}
