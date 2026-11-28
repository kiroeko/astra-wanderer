package hoststats

import (
	"os"
	"testing"
	"time"
)

func TestSamplerReportsRatiosAndCachesMeasurements(t *testing.T) {
	now := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	started := now
	read := sample{processCPU: time.Second, processTimeOK: true, workingSet: 2000, workingSetOK: true,
		totalCPU: 2000, idleCPU: 1000, systemTimeOK: true, memory: Memory{TotalBytes: 4000, AvailableBytes: 1000}, memoryOK: true}
	calls := 0
	sampler := &Sampler{pid: 42, logicalCPUs: 2, now: func() time.Time { return now }, read: func() sample {
		calls++
		return read
	}}
	first := sampler.Snapshot()
	if first.Process.ID != 42 || !first.SampledAt.Equal(started) || first.Process.CPUPercent != nil || first.System.CPUPercent != nil ||
		first.Process.WorkingSetBytes == nil || *first.Process.WorkingSetBytes != 2000 {
		t.Fatalf("unexpected first sample: %+v", first)
	}
	*first.Process.WorkingSetBytes = 9999
	first.System.Memory.AvailableBytes = 9999
	now = started.Add(200 * time.Millisecond)
	cached := sampler.Snapshot()
	if calls != 1 || *cached.Process.WorkingSetBytes != 2000 || cached.System.Memory.AvailableBytes != 1000 {
		t.Fatal("parallel readers can mutate or bypass the cached sample")
	}
	now = started.Add(time.Second)
	read.processCPU += 250 * time.Millisecond
	read.totalCPU += 800
	read.idleCPU += 200
	measured := sampler.Snapshot()
	if measured.Process.CPUPercent == nil || *measured.Process.CPUPercent != 12.5 || *measured.Process.CPUSeconds != 1.25 ||
		measured.System.CPUPercent == nil || *measured.System.CPUPercent != 75 {
		t.Fatalf("unexpected process/system CPU calculation: %+v", measured)
	}
	now = now.Add(time.Second)
	read.processCPU = 0
	read.totalCPU = 0
	read.workingSetOK, read.memoryOK = false, false
	invalid := sampler.Snapshot()
	if invalid.Process.CPUPercent != nil || invalid.System.CPUPercent != nil || invalid.Process.WorkingSetBytes != nil || invalid.System.Memory != nil {
		t.Fatalf("unavailable data was carried forward: %+v", invalid)
	}
}

func TestSamplerIdentifiesCurrentProcess(t *testing.T) {
	result := NewSampler().Snapshot()
	if result.Process.ID != os.Getpid() || result.LogicalCPUs < 1 || result.SampledAt.IsZero() {
		t.Fatalf("wrong process descriptor: %+v", result)
	}
}
