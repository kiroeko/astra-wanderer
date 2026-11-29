package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/jsondoc"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// REST adapters use their original path, authorization and validation. Only
// the explicitly projected input and result enter the common hook runner.
func restOperation[I, O any](id string) Operation {
	operation := NewOperation[I, O](OperationDefinition{ID: id, Summary: id}, nil)
	operation.rest = true
	return operation
}

func restOperations() []Operation {
	operations := []Operation{
		restOperation[DisplayNameHookInput, AccountHookView]("accounts.create"),
		restOperation[EmptyOperationInput, AccountHookView]("accounts.get"),
		restOperation[DisplayNameHookInput, AccountHookView]("accounts.update"),
		restOperation[EmptyOperationInput, AccountDeletionStatus]("accounts.delete"),
		restOperation[EmptyOperationInput, SessionHookView]("sessions.login"),
		restOperation[EmptyOperationInput, SessionHookView]("sessions.refresh"),
		restOperation[EmptyOperationInput, EmptyOperationInput]("sessions.logout"),
		restOperation[DisplayNameHookInput, SessionHookView]("sessions.guest"),
		restOperation[EmptyOperationInput, AccountHookView]("accounts.guest_upgrade"),
		restOperation[PlatformHookInput, SessionHookView]("sessions.platform_login"),
		restOperation[PlatformHookInput, EmptyOperationInput]("accounts.platform_link"),
		restOperation[PlatformHookInput, EmptyOperationInput]("accounts.platform_unlink"),
		restOperation[PlatformPurchaseHookInput, PlatformPurchaseHookView]("purchases.redeem"),
	}
	operations = append(operations, socialRESTOperations()...)
	operations = append(operations, guildRESTOperations()...)
	operations = append(operations, storageRESTOperations()...)
	operations = append(operations,
		restOperation[PartyDirectoryQuery, PartyDirectoryPage]("parties.directory"),
		restOperation[RoomListHookInput, []roomdirectory.RoomView]("rooms.list"),
		restOperation[RoomPageHookInput, roomdirectory.RoomSearchPage]("rooms.list_page"),
		restOperation[RoomLookupHookInput, []roomdirectory.RoomView]("rooms.lookup"),
		restOperation[RoomTargetHookInput, roomdirectory.RoomView]("rooms.get"),
		restOperation[EmptyOperationInput, MatchQueueOccupancyView]("matchmaking.queues"))
	return append(operations, rankingRESTOperations()...)
}

func gameOperationCaller(identity Identity) OperationCaller {
	return OperationCaller{ActorAccountID: identity.ID, SubjectAccountID: identity.ID, SessionID: identity.SessionID}
}

func restHookInput(operation *registeredOperation, raw []byte) (any, error) {
	if len(raw) > maxJSONBodyBytes || !json.Valid(raw) || !jsondoc.ValidDepth(raw, 64) {
		return nil, ErrInvalid
	}
	return operation.decode(raw)
}

func runRESTOperation[I, O any](a *API, ctx context.Context, id string, caller *OperationCaller, input I,
	execute func(context.Context, I) (O, error)) (O, error) {
	operation := a.operations[id]
	if operation == nil || !operation.rest || operation.input != reflect.TypeFor[I]() || operation.output != reflect.TypeFor[O]() {
		var zero O
		return zero, fmt.Errorf("unregistered REST operation or type mismatch for %q", id)
	}
	if len(operation.hooks) == 0 {
		return execute(ctx, input)
	}
	var result O
	ctx = withOperationTrace(ctx)
	ctx, cancel, err := operation.start(ctx)
	if err != nil {
		return result, err
	}
	defer cancel()
	a.logger.DebugContext(ctx, "Run server operation", "operation", id, "trace_id", OperationTraceID(ctx))
	decode := func(raw []byte) (any, error) { return restHookInput(operation, raw) }
	raw, err := encodeOperationJSON(input)
	if err != nil {
		return result, ErrInvalid
	}
	value, err := decode(raw)
	if err != nil {
		return result, err
	}
	value, raw, err = a.applyOperationBefore(ctx, operation, *caller, value, raw, decode)
	if err != nil {
		return result, err
	}
	err = a.operationCallback(ctx, id, "handler", func() error {
		var executeErr error
		result, executeErr = execute(ctx, *value.(*I))
		return executeErr
	})
	if err != nil {
		return result, err
	}
	encoded, err := encodeOperationJSON(result)
	if err == nil {
		a.observeOperation(ctx, operation, *caller, raw, encoded, decode)
	} else {
		a.logger.Warn("REST operation observation could not be encoded", "operation", id)
	}
	return result, nil
}

func runGameREST[I, O any](a *API, r *http.Request, user Identity, id string, input I,
	execute func(context.Context, I) (O, error)) (O, error) {
	return runGameOperation(a, r.Context(), user, id, input, execute)
}

func runGameOperation[I, O any](a *API, ctx context.Context, user Identity, id string, input I,
	execute func(context.Context, I) (O, error)) (O, error) {
	caller := gameOperationCaller(user)
	return runRESTOperation(a, ctx, id, &caller, input, execute)
}

func runGameRESTEmpty[I any](a *API, r *http.Request, user Identity, id string, input I,
	execute func(context.Context, I) error) error {
	return runGameOperationEmpty(a, r.Context(), user, id, input, execute)
}

func runGameOperationEmpty[I any](a *API, ctx context.Context, user Identity, id string, input I,
	execute func(context.Context, I) error) error {
	_, err := runGameOperation(a, ctx, user, id, input, func(ctx context.Context, input I) (EmptyOperationInput, error) {
		return EmptyOperationInput{}, execute(ctx, input)
	})
	return err
}

// DisplayNameHookInput excludes the immutable profile revision and all
// account credentials. On registration the before hook has no caller ID.
type DisplayNameHookInput struct {
	DisplayName string `json:"display_name"`
}

type AccountHookView struct {
	ID              string `json:"id"`
	DisplayName     string `json:"display_name"`
	Guest           bool   `json:"guest"`
	ProfileRevision string `json:"profile_revision"`
}

func accountHookView(account Account) AccountHookView {
	return AccountHookView{account.ID, account.DisplayName, account.Guest, account.ProfileRevision}
}

// SessionHookView contains times only. The verified IDs are in the caller
// passed to after hooks. Tokens and credential materials are never projected.
type SessionHookView struct {
	AccessExpires  time.Time `json:"access_expires"`
	RefreshExpires time.Time `json:"refresh_expires"`
}

// PlatformHookInput identifies the configured provider, not the provider's
// subject or credential. The original provider remains authoritative.
type PlatformHookInput struct {
	Provider string `json:"provider"`
}

type PlatformPurchaseHookInput struct {
	PlatformHookInput
	CharacterID string `json:"character_id"`
}

type PlatformPurchaseHookView struct {
	Product string    `json:"product"`
	Gold    int64     `json:"gold"`
	Item    ItemStack `json:"item"`
}

func runAccountREST[I any](a *API, ctx context.Context, id string, caller OperationCaller, input I,
	execute func(context.Context, I) (Account, error)) (account Account, err error) {
	_, err = runRESTOperation(a, ctx, id, &caller, input, func(ctx context.Context, input I) (AccountHookView, error) {
		created, err := execute(ctx, input)
		if err != nil {
			return AccountHookView{}, err
		}
		account = created
		caller.ActorAccountID, caller.SubjectAccountID = created.ID, created.ID
		return accountHookView(created), nil
	})
	return
}

func runSessionREST[I any](a *API, ctx context.Context, id string, caller OperationCaller, input I,
	execute func(context.Context, I) (Session, error)) (session Session, err error) {
	_, err = runRESTOperation(a, ctx, id, &caller, input, func(ctx context.Context, input I) (SessionHookView, error) {
		issued, err := execute(ctx, input)
		if err != nil {
			return SessionHookView{}, err
		}
		session = issued
		caller = gameOperationCaller(issued.Identity)
		return SessionHookView{issued.AccessExpires, issued.RefreshExpires}, nil
	})
	return
}
