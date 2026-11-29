package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
)

func bindGameOperation[I, O any](a *API, id string) httpapi.GameOperation[I, O] {
	return func(ctx context.Context, user Identity, input I, execute func(context.Context, I) (O, error)) (O, error) {
		return runGameOperation(a, ctx, user, id, input, execute)
	}
}

func bindGameChange[I any](a *API, id string) httpapi.GameChange[I] {
	return func(ctx context.Context, user Identity, input I, execute func(context.Context, I) error) error {
		return runGameOperationEmpty(a, ctx, user, id, input, execute)
	}
}
