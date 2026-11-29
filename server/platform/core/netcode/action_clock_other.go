//go:build !windows

package netcode

import "time"

func newActionTraceClock() (func() int64, error) {
	origin := time.Now()
	return func() int64 { return time.Since(origin).Nanoseconds() }, nil
}
