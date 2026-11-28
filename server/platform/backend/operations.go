package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	operationMaxCount    = 128
	operationMaxHooks    = 8
	operationMaxResponse = 256 << 10
	operationAfterBudget = 500 * time.Millisecond
)

var operationID = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[._-][a-z0-9]+)*$`)

// OperationDefinition describes a trusted Go-registered JSON operation.
// OperatorPermission is the domain read or write grant for explorer calls.
type OperationDefinition struct {
	ID                 string
	Summary            string
	InputSchema        json.RawMessage
	InputExample       json.RawMessage
	Timeout            time.Duration
	OperatorPermission string
	TargetAccount      bool
}

// OperationCaller contains verified caller information. On an operator call,
// SubjectAccountID is a separately authorized target and has no game session.
type OperationCaller struct {
	ActorAccountID   string
	SubjectAccountID string
	SessionID        string
	Operator         bool
}

type Operation struct {
	definition OperationDefinition
	input      reflect.Type
	output     reflect.Type
	decode     func([]byte) (any, error)
	readResult func([]byte) (any, error)
	execute    func(context.Context, OperationCaller, any) (any, error)
	mutate     func(context.Context, OperatorMutationTx, OperationCaller, any) (any, error)
	method     string
	path       string
	status     int
	rest       bool // Input is decoded by an existing REST handler.
}

// NewOperation creates a typed player RPC. Register it in APIOptions. Input
// is a JSON struct. The declared schema is checked before the handler runs.
func NewOperation[I, O any](definition OperationDefinition, handler func(context.Context, OperationCaller, I) (O, error)) Operation {
	operation := Operation{definition: definition, input: reflect.TypeFor[I](), output: reflect.TypeFor[O](),
		decode: func(raw []byte) (any, error) {
			input := new(I)
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(input); err != nil {
				return nil, err
			}
			if decoder.Decode(new(any)) != io.EOF {
				return nil, ErrInvalid
			}
			return input, nil
		}, readResult: func(raw []byte) (any, error) {
			output := new(O)
			return output, json.Unmarshal(raw, output)
		}}
	if handler != nil {
		operation.execute = func(ctx context.Context, caller OperationCaller, input any) (any, error) {
			return handler(ctx, caller, *input.(*I))
		}
	}
	return operation
}

// NewOperatorMutation registers a typed, operator-only write for one account.
// OperatorPermission must be a registered domain .write permission. The
// framework owns the transaction and commits the audit and retry receipt with
// the effects made through tx. Return data safe for the targeted operator receipt.
func NewOperatorMutation[I, O any](definition OperationDefinition,
	handler func(context.Context, OperatorMutationTx, OperationCaller, I) (O, error),
) Operation {
	definition.TargetAccount = true
	operation := NewOperation[I, O](definition, nil)
	if handler != nil {
		operation.mutate = func(ctx context.Context, tx OperatorMutationTx, caller OperationCaller, input any) (any, error) {
			return handler(ctx, tx, caller, *input.(*I))
		}
	}
	return operation
}

type OperationHook struct {
	id     string
	input  reflect.Type
	output reflect.Type
	before func(context.Context, OperationCaller, any) error
	after  func(context.Context, OperationCaller, any, any) error
}

// NewOperationHook allows a before hook to reject or rewrite its typed input.
// An after hook observes a successful result and cannot mutate the response.
func NewOperationHook[I, O any](id string, before func(context.Context, OperationCaller, *I) error,
	after func(context.Context, OperationCaller, I, O) error) OperationHook {
	hook := OperationHook{id: id, input: reflect.TypeFor[I](), output: reflect.TypeFor[O]()}
	if before != nil {
		hook.before = func(ctx context.Context, caller OperationCaller, input any) error {
			return before(ctx, caller, input.(*I))
		}
	}
	if after != nil {
		hook.after = func(ctx context.Context, caller OperationCaller, input, output any) error {
			return after(ctx, caller, *input.(*I), *output.(*O))
		}
	}
	return hook
}

type registeredOperation struct {
	Operation
	schema *jsonschema.Schema
	hooks  []OperationHook
	slots  chan struct{}
}

type operationRegistry map[string]*registeredOperation

func validOperationID(id string) bool { return len(id) <= 64 && operationID.MatchString(id) }

func makeOperationRegistry(operations []Operation, hooks []OperationHook) (operationRegistry, error) {
	if len(hooks) > len(operations)*operationMaxHooks {
		return nil, ErrInvalid
	}
	registry := make(operationRegistry, len(operations))
	var catalogCount int
	for _, operation := range operations {
		definition := &operation.definition
		if !validOperationID(definition.ID) || registry[definition.ID] != nil ||
			operation.execute == nil && operation.mutate == nil && !operation.rest ||
			operation.input.Kind() != reflect.Struct || !validOperationSummary(definition.Summary) ||
			definition.Timeout < 0 || definition.Timeout > 4*time.Second {
			return nil, fmt.Errorf("operation %q: %w", definition.ID, ErrInvalid)
		}
		if operation.mutate != nil {
			if _, found := operatorRules[definition.OperatorPermission]; !found || !strings.HasSuffix(definition.OperatorPermission, ".write") {
				return nil, fmt.Errorf("operation %q has an invalid operator write permission: %w", definition.ID, ErrInvalid)
			}
		} else if definition.OperatorPermission != "" {
			if _, found := operatorRules[definition.OperatorPermission]; !found || !strings.HasSuffix(definition.OperatorPermission, ".read") ||
				operation.method != "" && operation.method != "GET" {
				return nil, fmt.Errorf("operation %q has an invalid operator read permission: %w", definition.ID, ErrInvalid)
			}
		} else if definition.TargetAccount {
			return nil, fmt.Errorf("operation %q has no operator permission: %w", definition.ID, ErrInvalid)
		}
		if definition.Timeout == 0 {
			definition.Timeout = 3 * time.Second
		}
		if operation.rest {
			registry[definition.ID] = &registeredOperation{Operation: operation, slots: make(chan struct{}, 32)}
			continue
		}
		catalogCount++
		if catalogCount > operationMaxCount {
			return nil, ErrInvalid
		}
		schema, err := compileOperationSchema(definition.ID, definition.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("operation %q input schema: %w", definition.ID, err)
		}
		definition.InputSchema = slices.Clone(definition.InputSchema)
		if len(definition.InputExample) == 0 {
			definition.InputExample = json.RawMessage(`{}`)
		}
		definition.InputExample = slices.Clone(definition.InputExample)
		registered := &registeredOperation{Operation: operation, schema: schema, slots: make(chan struct{}, 32)}
		if _, err := registered.decodeInput(definition.InputExample); err != nil {
			return nil, fmt.Errorf("operation %q input example: %w", definition.ID, err)
		}
		registry[definition.ID] = registered
	}
	for _, hook := range hooks {
		operation := registry[hook.id]
		if operation == nil || operation.mutate != nil || operation.input != hook.input || operation.output != hook.output ||
			hook.before == nil && hook.after == nil || len(operation.hooks) == operationMaxHooks {
			return nil, fmt.Errorf("operation hook %q: %w", hook.id, ErrInvalid)
		}
		operation.hooks = append(operation.hooks, hook)
	}
	return registry, nil
}

func validOperationSummary(summary string) bool {
	return summary != "" && len(summary) <= 512 && utf8.ValidString(summary)
}

func compileOperationSchema(id string, raw []byte) (*jsonschema.Schema, error) {
	if len(raw) > 32<<10 || !validOperationJSON(raw) {
		return nil, ErrInvalid
	}
	document, err := decodeConfigJSON(raw)
	object, isObject := document.(map[string]any)
	if err != nil || !isObject || object["type"] != "object" || object["additionalProperties"] != false {
		return nil, ErrInvalid
	}
	url := "https://astra.invalid/operations/" + id
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(localConfigSchemas{})
	if err := compiler.AddResource(url, document); err != nil {
		return nil, err
	}
	return compiler.Compile(url)
}

func validOperationJSON(raw []byte) bool {
	return utf8.Valid(raw) && json.Valid(raw) && validJSONDepth(raw, 60)
}

func (operation *registeredOperation) decodeInput(raw []byte) (any, error) {
	if len(raw) > maxJSONBodyBytes || !validOperationJSON(raw) {
		return nil, ErrInvalid
	}
	document, err := decodeConfigJSON(raw)
	if err != nil || operation.schema.Validate(document) != nil {
		return nil, ErrInvalid
	}
	input, err := operation.decode(raw)
	if err == nil {
		return input, nil
	}
	var incompatible *json.UnmarshalTypeError
	if errors.As(err, &incompatible) && strings.HasPrefix(incompatible.Value, "number ") && exactOperationIntegers(document) {
		// JSON Schema accepts values such as 2.0 or 2e0 as integers. Retry
		// typed decoding using exact integer literals without float rounding.
		canonical, err := encodeOperationJSON(document)
		if err == nil && len(canonical) <= maxJSONBodyBytes {
			if input, err := operation.decode(canonical); err == nil {
				return input, nil
			}
		}
	}
	return nil, ErrInvalid
}

func exactOperationInteger(value any) (any, bool) {
	switch member := value.(type) {
	case json.Number:
		if strings.ContainsAny(string(member), ".eE") {
			if exact, ok := new(big.Rat).SetString(string(member)); ok && exact.IsInt() {
				return json.Number(exact.Num().String()), true
			}
		}
	case map[string]any, []any:
		return member, exactOperationIntegers(member)
	}
	return value, false
}

func exactOperationIntegers(document any) bool {
	changed := false
	switch fields := document.(type) {
	case map[string]any:
		for key, value := range fields {
			normalized, replaced := exactOperationInteger(value)
			if replaced {
				fields[key], changed = normalized, true
			}
		}
	case []any:
		for index, value := range fields {
			normalized, replaced := exactOperationInteger(value)
			if replaced {
				fields[index], changed = normalized, true
			}
		}
	}
	return changed
}

func encodeOperationJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

func (a *API) runOperation(ctx context.Context, operation *registeredOperation, caller OperationCaller, raw []byte) ([]byte, error) {
	ctx = withOperationTrace(ctx)
	ctx, cancel, err := operation.start(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	a.logger.DebugContext(ctx, "Run server operation", "operation", operation.definition.ID, "trace_id", OperationTraceID(ctx))
	input, err := operation.decodeInput(raw)
	if err != nil {
		return nil, err
	}
	input, raw, err = a.applyOperationBefore(ctx, operation, caller, input, raw, operation.decodeInput)
	if err != nil {
		return nil, err
	}
	var output []byte
	err = a.operationCallback(ctx, operation.definition.ID, "handler", func() error {
		value, err := operation.execute(ctx, caller, input)
		if err != nil {
			return err
		}
		output, err = encodeOperationJSON(value)
		// The older structured APIs already define their own response limits.
		if err == nil && operation.method == "" && (len(output) > operationMaxResponse || !validOperationJSON(output)) {
			return errors.New("operation response exceeds its JSON limits")
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(operation.hooks) != 0 {
		a.observeOperation(ctx, operation, caller, raw, output, operation.decodeInput)
	}
	return output, nil
}

func (operation *registeredOperation) start(ctx context.Context) (context.Context, context.CancelFunc, error) {
	select {
	case operation.slots <- struct{}{}:
		work, cancel := context.WithTimeout(ctx, operation.definition.Timeout)
		return work, func() {
			cancel()
			<-operation.slots
		}, nil
	default:
		return nil, nil, errRateLimited
	}
}

func (a *API) applyOperationBefore(ctx context.Context, operation *registeredOperation, caller OperationCaller, input any,
	raw []byte, decode func([]byte) (any, error)) (any, []byte, error) {
	for _, hook := range operation.hooks {
		if hook.before == nil {
			continue
		}
		if err := a.operationCallback(ctx, operation.definition.ID, "before", func() error {
			return hook.before(ctx, caller, input)
		}); err != nil {
			return nil, nil, err
		}
		encoded, err := encodeOperationJSON(input)
		if err != nil {
			return nil, nil, ErrInvalid
		}
		input, err = decode(encoded)
		if err != nil {
			return nil, nil, err
		}
		raw = encoded
	}
	return input, raw, nil
}

func (a *API) observeOperation(ctx context.Context, operation *registeredOperation, caller OperationCaller, raw, output []byte,
	decode func([]byte) (any, error)) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), operationAfterBudget)
	defer cancel()
	for _, hook := range operation.hooks {
		if hook.after == nil {
			continue
		}
		err := a.operationCallback(ctx, operation.definition.ID, "after", func() error {
			input, err := decode(raw)
			if err != nil {
				return err
			}
			result, err := operation.readResult(output)
			if err != nil {
				return err
			}
			return hook.after(ctx, caller, input, result)
		})
		if err != nil {
			a.logger.WarnContext(ctx, "Operation after hook failed", "operation", operation.definition.ID, "trace_id", OperationTraceID(ctx))
		}
	}
}

func (a *API) operationCallback(ctx context.Context, id, phase string, action func() error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer func() {
		if recover() != nil {
			a.logger.ErrorContext(ctx, "Operation callback panicked", "operation", id, "phase", phase, "trace_id", OperationTraceID(ctx))
			err = errors.New("operation callback failed")
		}
	}()
	return action()
}
