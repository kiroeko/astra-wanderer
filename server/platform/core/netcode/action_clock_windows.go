package netcode

import (
	"errors"
	"syscall"
	"time"
	"unsafe"
)

func newActionTraceClock() (func() int64, error) {
	// On Windows time.Now uses the shared interrupt-time clock, whose samples
	// can collapse the start and end of a sub-millisecond world step.
	kernel := syscall.NewLazyDLL("kernel32.dll")
	frequencyProc := kernel.NewProc("QueryPerformanceFrequency")
	counterProc := kernel.NewProc("QueryPerformanceCounter")
	var frequency, origin int64
	if ok, _, _ := frequencyProc.Call(uintptr(unsafe.Pointer(&frequency))); ok == 0 || frequency <= 0 {
		return nil, errors.New("query combat trace clock frequency")
	}
	if ok, _, _ := counterProc.Call(uintptr(unsafe.Pointer(&origin))); ok == 0 {
		return nil, errors.New("initialize combat trace clock")
	}
	nanosecondsPerCount := float64(time.Second) / float64(frequency)
	return func() int64 {
		var tick int64
		if ok, _, _ := counterProc.Call(uintptr(unsafe.Pointer(&tick))); ok == 0 {
			return -1
		}
		return int64(float64(tick-origin) * nanosecondsPerCount)
	}, nil
}
