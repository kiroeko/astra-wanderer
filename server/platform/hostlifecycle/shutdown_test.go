package hostlifecycle

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestShutdownRunsOrderedHooksAndAggregatesFailures(t *testing.T) {
	var order []string
	before, core, after := errors.New("before failed"), errors.New("close failed"), errors.New("after failed")
	hook := func(name string, err error) Hook {
		return func(context.Context) error {
			order = append(order, name)
			return err
		}
	}
	hooks := Hooks{
		BeforeShutdown: []Hook{hook("before first", before), func(context.Context) error { panic("callback failure") }, hook("before last", nil)},
		AfterShutdown:  []Hook{hook("after first", after), hook("after last", nil)},
	}
	err := hooks.Shutdown(t.Context(), time.Second, func() error {
		order = append(order, "core")
		return core
	})
	want := []string{"before first", "before last", "core", "after first", "after last"}
	if !slices.Equal(order, want) || !errors.Is(err, before) || !errors.Is(err, core) || !errors.Is(err, after) ||
		!strings.Contains(err.Error(), "before shutdown hook 2: panic: callback failure") {
		t.Fatalf("shutdown order %+v, errors %v", order, err)
	}
}

func TestShutdownBoundsUncooperativeCallback(t *testing.T) {
	phaseCtx := make(chan context.Context, 1)
	release := make(chan struct{})
	defer close(release)
	calls := make(chan string, 3)
	hooks := Hooks{
		BeforeShutdown: []Hook{func(ctx context.Context) error { phaseCtx <- ctx; <-release; return nil }},
		AfterShutdown: []Hook{func(ctx context.Context) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			calls <- "after"
			return nil
		}},
	}
	budget := 100 * time.Millisecond
	result := make(chan error, 1)
	go func() { result <- hooks.Shutdown(t.Context(), budget, func() error { calls <- "core"; return nil }) }()
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) || len(calls) != 2 || <-calls != "core" || <-calls != "after" {
			t.Fatalf("blocked callback skipped cleanup or after phase: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown waited indefinitely for its callback")
	}
	select {
	case ctx := <-phaseCtx:
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("callback was left with active context: %v", ctx.Err())
		}
	default:
		t.Fatal("callback did not start before the deadline")
	}
}

func TestShutdownCleansUpAfterCallerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var cleaned bool
	hooks := Hooks{BeforeShutdown: []Hook{func(context.Context) error { return errors.New("unexpected hook") }}}
	if err := hooks.Shutdown(ctx, time.Second, func() error { cleaned = true; return nil }); !errors.Is(err, context.Canceled) || !cleaned {
		t.Fatalf("canceled shutdown: %v, cleaned=%t", err, cleaned)
	}
}
