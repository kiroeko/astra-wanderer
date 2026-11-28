package backend

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestMaintenanceJobKeepsOneAttemptInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		wake := make(chan struct{}, 1)
		started := make(chan context.Context, 1)
		release := make(chan struct{})
		done := make(chan struct{})
		calls := 0
		go func() {
			defer close(done)
			runMaintenanceJob(ctx, wake, func(work context.Context) {
				calls++
				if calls == 1 {
					started <- work
					<-release
				}
			})
		}()

		wake <- struct{}{}
		first := <-started
		wake <- struct{}{}
		time.Sleep(maintenanceInterval)
		synctest.Wait()
		firstCalls, firstErr := calls, first.Err()
		close(release)
		synctest.Wait()
		resumed := calls
		cancel()
		<-done

		if firstCalls != 1 || firstErr != context.DeadlineExceeded || resumed < 2 {
			t.Fatalf("attempt or wake was mishandled: started %d while blocked, error %v, resumed count %d", firstCalls, firstErr, resumed)
		}
	})
}
