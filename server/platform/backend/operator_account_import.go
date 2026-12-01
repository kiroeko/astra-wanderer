package backend

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/accountrestore"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

const accountImportPermission = accountrestore.Permission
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
type AccountImportGamePlan = accountrestore.GamePlan
type AccountImportGameData = accountrestore.PrepareGameRestore

type operatorAccountImportInput struct {
	Archive          json.RawMessage `json:"archive"`
	Reason           string          `json:"reason"`
	ConfirmAccountID string          `json:"confirm_account_id,omitempty"`
	Username         string          `json:"username,omitempty"`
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

type operatorAccountImportReceipt = accountrestore.Receipt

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
		username, validUsername := identity.NormalizeUsername(input.Username)
		email, validEmail := identity.NormalizeOptionalEmail(input.Email)
		if !validUsername || !validEmail || !validPassword(input.Password) || input.ConfirmAccountID != "" {
			return ErrInvalid
		}
		input.Username, input.Email = username, email
	} else if input.ConfirmAccountID != target || input.Username != "" || input.Email != "" || input.Password != "" {
		return ErrInvalid
	}
	plan, game, _, err := a.describeAccountImport(input.Archive)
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
	receipt, err := a.restoreOperatorAccount(ctx, actor, access, target, key, input, plan, game)
	if errors.Is(err, ErrInvalid) {
		return errAccountImportInvalid
	}
	return Respond(w, receipt, err)
}

func (a *API) restoreOperatorAccount(ctx context.Context, actor Identity, access [32]byte, target, key string,
	input operatorAccountImportInput, plan accountImportPlan, game AccountImportGamePlan) (operatorAccountImportReceipt, error) {
	return accountrestore.Apply(ctx, a.store.db, a.store.passwords, actor, access, GoldCurrency,
		slices.Collect(maps.Keys(a.collections)), accountrestore.Request{
			Target: target, Key: key, Reason: input.Reason, Username: input.Username, Email: input.Email,
			Password: input.Password, ArchiveHash: sha256.Sum256(input.Archive),
		}, plan.snapshot(), accountrestore.Effects{
			LockActivity: a.lockAccountImportActivity, CheckActivity: a.checkAccountImportTarget, RestoreGame: game.Apply,
		})
}

func (a *API) lockAccountImportActivity(ctx context.Context, tx *sql.Tx) (func(), error) {
	if err := matchmaking.LockAccountActivityTx(ctx, tx); err != nil {
		if errors.Is(err, matchmaking.ErrBusy) {
			return nil, errRateLimited
		}
		return nil, err
	}
	if a.rooms.directory != nil {
		return nil, nil
	}
	// A standalone host has no directory seats, so fence local admission and creation.
	a.rooms.admitMu.Lock()
	a.rooms.mu.Lock()
	return func() {
		a.rooms.mu.Unlock()
		a.rooms.admitMu.Unlock()
	}, nil
}

func (a *API) checkAccountImportTarget(ctx context.Context, tx *sql.Tx, account string) error {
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
	busy, err := directory.HasAccountPlacementsTx(ctx, tx, account)
	if err != nil {
		return err
	}
	if busy {
		return errAccountImportActive
	}
	busy, err = matchmaking.HasPendingAccountActivityTx(ctx, tx, account)
	if err != nil {
		return err
	}
	if busy {
		return errAccountImportActive
	}
	return nil
}
