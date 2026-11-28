// Package hostlifecycle coordinates trusted host shutdown callbacks.
package hostlifecycle

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Hook must stop work when its context ends. A handler that ignores its
// context can outlive its phase, so it must not own a host cleanup resource.
type Hook func(context.Context) error

// Hooks run in registration order around core shutdown. Configure these
// lists during host assembly, before the host starts accepting traffic.
type Hooks struct {
	BeforeShutdown []Hook
	AfterShutdown  []Hook
}

// Shutdown gives each hook phase an independent time budget. The trusted
// cleanup function runs synchronously even if the callbacks fail or time out.
// Its own room and transport deadlines remain under the host's control.
func (h Hooks) Shutdown(ctx context.Context, budget time.Duration, cleanup func() error) error {
	before := runHooks(ctx, budget, "before shutdown", h.BeforeShutdown)
	core := cleanup()
	after := runHooks(ctx, budget, "after shutdown", h.AfterShutdown)
	return errors.Join(before, core, after)
}

func runHooks(parent context.Context, budget time.Duration, phase string, callbacks []Hook) error {
	if len(callbacks) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	var failures error
	for index, callback := range callbacks {
		if err := ctx.Err(); err != nil {
			return errors.Join(failures, fmt.Errorf("%s hooks: %w", phase, err))
		}
		if callback == nil {
			continue
		}
		result := make(chan error, 1)
		go func() {
			err := callHook(ctx, callback)
			result <- errors.Join(err, ctx.Err())
		}()
		select {
		case err := <-result:
			if err != nil {
				failures = errors.Join(failures, fmt.Errorf("%s hook %d: %w", phase, index+1, err))
			}
		case <-ctx.Done():
			return errors.Join(failures, fmt.Errorf("%s hook %d: %w", phase, index+1, ctx.Err()))
		}
	}
	return failures
}

func callHook(ctx context.Context, callback Hook) (err error) {
	defer func() {
		if cause := recover(); cause != nil {
			err = fmt.Errorf("panic: %v", cause)
		}
	}()
	return callback(ctx)
}
