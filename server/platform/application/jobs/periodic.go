// Package jobs runs the periodic work that a host explicitly selects.
package jobs

import (
	"context"
	"time"
)

// Periodic executes one bounded attempt per timer or wake signal.
func Periodic(ctx context.Context, interval, budget time.Duration, wake <-chan struct{}, run func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-wake:
		}
		if ctx.Err() != nil {
			return
		}
		work, cancel := context.WithTimeout(ctx, budget)
		run(work)
		cancel()
	}
}
