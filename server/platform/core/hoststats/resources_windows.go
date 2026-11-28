package hoststats

import (
	"syscall"
	"time"
	"unsafe"
)

var kernel32 = syscall.NewLazyDLL("kernel32.dll")

var (
	getProcessMemoryInfo = kernel32.NewProc("K32GetProcessMemoryInfo")
	getSystemTimes       = kernel32.NewProc("GetSystemTimes")
	globalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
)

type processMemoryCounters struct {
	size, pageFaults                 uint32
	peakWorkingSet, workingSet       uintptr
	peakPagedPool, pagedPool         uintptr
	peakNonPagedPool, nonPagedPool   uintptr
	pagefileUsage, peakPagefileUsage uintptr
}

type memoryStatusEx struct {
	size, memoryLoad                 uint32
	totalPhysical, availablePhysical uint64
	totalPagefile, availablePagefile uint64
	totalVirtual, availableVirtual   uint64
	availableExtendedVirtual         uint64
}

func readResources() sample {
	var result sample
	if self, err := syscall.GetCurrentProcess(); err == nil {
		var created, exited, kernel, user syscall.Filetime
		if syscall.GetProcessTimes(self, &created, &exited, &kernel, &user) == nil {
			result.processCPU = time.Duration(fileTimeTicks(kernel)+fileTimeTicks(user)) * 100 * time.Nanosecond
			result.processTimeOK = true
		}
		var memory processMemoryCounters
		memory.size = uint32(unsafe.Sizeof(memory))
		if ok, _, _ := getProcessMemoryInfo.Call(uintptr(self), uintptr(unsafe.Pointer(&memory)), uintptr(memory.size)); ok != 0 {
			result.workingSet = uint64(memory.workingSet)
			result.workingSetOK = true
		}
	}
	var idle, kernel, user syscall.Filetime
	if ok, _, _ := getSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user))); ok != 0 {
		// Windows includes idle time in the kernel count.
		result.totalCPU = fileTimeTicks(kernel) + fileTimeTicks(user)
		result.idleCPU = fileTimeTicks(idle)
		result.systemTimeOK = true
	}
	var memory memoryStatusEx
	memory.size = uint32(unsafe.Sizeof(memory))
	if ok, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&memory))); ok != 0 && memory.totalPhysical > 0 {
		result.memory = Memory{TotalBytes: memory.totalPhysical, AvailableBytes: memory.availablePhysical}
		result.memoryOK = true
	}
	return result
}

func fileTimeTicks(value syscall.Filetime) uint64 {
	return uint64(value.HighDateTime)<<32 | uint64(value.LowDateTime)
}
