package backend

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
)

const operatorMutationAction = "mutate_operation"

// OperatorMutationTx runs statements inside a framework-owned transaction for
// the duration of an operator mutation callback. Use its methods for all
// effects and let the framework manage the transaction lifecycle.
type OperatorMutationTx struct {
	tx *sql.Tx
}

// ExecContext executes a statement that does not return rows.
func (tx OperatorMutationTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return tx.tx.ExecContext(ctx, query, args...)
}

// QueryContext executes a statement that returns rows.
func (tx OperatorMutationTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return tx.tx.QueryContext(ctx, query, args...)
}

// QueryRowContext executes a statement expected to return at most one row.
func (tx OperatorMutationTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return tx.tx.QueryRowContext(ctx, query, args...)
}

type operatorOperationReceipt struct {
	AccountID string `json:"account_id"`
	Result    string `json:"result"`
}

func (a *API) invokeOperatorMutation(w http.ResponseWriter, r *http.Request, actor Identity, operation *registeredOperation,
	target, reason string, raw []byte,
) error {
	requestKey := r.Header.Get("Idempotency-Key")
	if !ValidKey(requestKey, 96) {
		return ErrInvalid
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	access, ok := tokenHash(token)
	if !ok {
		return ErrUnauthorized
	}
	ctx, cancel, err := operation.start(withOperationTrace(r.Context()))
	if err != nil {
		return err
	}
	defer cancel()
	input, err := operation.decodeInput(raw)
	if err != nil {
		return err
	}
	fingerprint, err := encodeOperationJSON(input)
	if err != nil {
		return ErrInvalid
	}
	definition := operation.definition
	pair := orderedPair(actor.ID, target)
	guard := func(tx *sql.Tx) error {
		if err := lockAccounts(ctx, tx, slices.Compact([]string{pair.first, pair.second})...); err != nil {
			return err
		}
		// Lock the applied template until commit so concurrent grant changes
		// and writes have a well-defined order.
		var template string
		err := tx.QueryRowContext(ctx, `SELECT p.template_key FROM accounts a JOIN operator_acl_templates p
			ON p.template_key = a.operator_acl_key WHERE a.id = $1 FOR SHARE OF p`, actor.ID).Scan(&template)
		if err != nil && !IsMissing(err) {
			return err
		}
		if err := requireOperatorPermissions(ctx, tx, actor,
			operationsReadPermission, operationsInvokePermission, operationsMutatePermission, definition.OperatorPermission, "accounts.read",
		); err != nil {
			return err
		}
		return lockAccessSession(ctx, tx, actor, access)
	}
	caller := OperationCaller{ActorAccountID: actor.ID, SubjectAccountID: target, SessionID: actor.SessionID, Operator: true}
	details := struct {
		Operation string `json:"operation_id"`
	}{definition.ID}
	receipt, err := recordOperatorChangeWithFingerprint(ctx, a.store, actor, operationsMutatePermission,
		requestKey, operatorMutationAction, target, reason, details, fingerprint, nil, func(tx *sql.Tx) (operatorOperationReceipt, error) {
			var output []byte
			err := a.operationCallback(ctx, definition.ID, "operator mutation", func() error {
				result, err := operation.mutate(ctx, OperatorMutationTx{tx: tx}, caller, input)
				if err != nil {
					return err
				}
				output, err = encodeOperationJSON(result)
				if err == nil && (len(output) > operationMaxResponse || !validOperationJSON(output)) {
					return errors.New("operation response exceeds its JSON limits")
				}
				return err
			})
			// Keeping the account explicit lets account deletion erase this
			// receipt. The result keeps its exact JSON text, including numbers.
			return operatorOperationReceipt{AccountID: target, Result: string(output)}, err
		}, guard)
	if err != nil {
		return err
	}
	return writeOperationResponse(w, http.StatusOK, []byte(receipt.Result))
}
