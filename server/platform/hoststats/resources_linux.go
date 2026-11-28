package hoststats

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func readResources() sample {
	var result sample
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) == nil {
		result.processCPU = time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
		result.processTimeOK = true
	}
	if data, err := os.ReadFile("/proc/self/statm"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) >= 2 {
			pages, err := strconv.ParseUint(fields[1], 10, 64)
			if err == nil {
				result.workingSet = pages * uint64(os.Getpagesize())
				result.workingSetOK = true
			}
		}
	}
	if file, err := os.Open("/proc/stat"); err == nil {
		scanner := bufio.NewScanner(file)
		if scanner.Scan() {
			result.totalCPU, result.idleCPU, result.systemTimeOK = parseCPUStat(scanner.Text())
		}
		file.Close()
	}
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		result.memory, result.memoryOK = parseMemInfo(string(data))
	}
	return result
}

func parseCPUStat(line string) (total, idle uint64, ok bool) {
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	// Guest and guest_nice are already included in user and nice.
	for index, raw := range fields[1:min(len(fields), 9)] {
		value, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		total += value
		if index == 3 || index == 4 {
			idle += value
		}
	}
	return total, idle, true
}

func parseMemInfo(data string) (Memory, bool) {
	var total, available uint64
	var hasAvailable bool
	for line := range strings.SplitSeq(data, "\n") {
		name, raw, found := strings.Cut(line, ":")
		if !found || name != "MemTotal" && name != "MemAvailable" {
			continue
		}
		fields := strings.Fields(raw)
		if len(fields) != 2 || fields[1] != "kB" {
			return Memory{}, false
		}
		value, err := strconv.ParseUint(fields[0], 10, 54)
		if err != nil {
			return Memory{}, false
		}
		if name == "MemTotal" {
			total = value * 1024
		} else {
			available, hasAvailable = value*1024, true
		}
	}
	return Memory{TotalBytes: total, AvailableBytes: available}, total > 0 && hasAvailable && available <= total
}
