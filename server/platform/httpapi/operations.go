package httpapi

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type PageInput struct {
	Cursor string `json:"cursor"`
	Limit  int    `json:"limit"`
}

type EmptyInput struct{}

// GameOperation lets a host apply its operation policy while the feature
// keeps ownership of the query and its input constraints.
type GameOperation[I, O any] func(context.Context, identity.Identity, I, func(context.Context, I) (O, error)) (O, error)

func (run GameOperation[I, O]) Invoke(ctx context.Context, actor identity.Identity, input I, execute func(context.Context, I) (O, error)) (O, error) {
	if run == nil {
		return execute(ctx, input)
	}
	return run(ctx, actor, input, execute)
}

type GameChange[I any] func(context.Context, identity.Identity, I, func(context.Context, I) error) error

func (run GameChange[I]) Invoke(ctx context.Context, actor identity.Identity, input I, execute func(context.Context, I) error) error {
	if run == nil {
		return execute(ctx, input)
	}
	return run(ctx, actor, input, execute)
}
