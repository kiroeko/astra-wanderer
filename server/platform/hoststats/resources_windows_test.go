package hoststats

import "testing"

func TestWindowsResourceCounters(t *testing.T) {
	sample := readResources()
	if !sample.processTimeOK || !sample.workingSetOK || sample.workingSet < 1024 ||
		!sample.systemTimeOK || sample.totalCPU == 0 || sample.idleCPU > sample.totalCPU ||
		!sample.memoryOK || sample.memory.TotalBytes < sample.workingSet || sample.memory.AvailableBytes > sample.memory.TotalBytes {
		t.Fatalf("invalid native Windows counters: %+v", sample)
	}
}
