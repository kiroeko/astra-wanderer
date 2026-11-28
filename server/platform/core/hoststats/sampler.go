// Package hoststats samples process and machine resources independently of a
// game's simulation and transport loops.
package hoststats

import (
	"os"
	"runtime"
	"sync"
	"time"
)

const sampleInterval = 500 * time.Millisecond

type Memory struct {
	TotalBytes     uint64 `json:"total_bytes"`
	AvailableBytes uint64 `json:"available_bytes"`
}

type Process struct {
	ID              int      `json:"pid"`
	CPUSeconds      *float64 `json:"cpu_seconds,omitempty"`
	CPUPercent      *float64 `json:"cpu_percent,omitempty"`
	WorkingSetBytes *uint64  `json:"working_set_bytes,omitempty"`
}

type System struct {
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
	Memory     *Memory  `json:"memory,omitempty"`
}

type Snapshot struct {
	SampledAt   time.Time `json:"sampled_at"`
	LogicalCPUs int       `json:"logical_cpus"`
	Process     Process   `json:"process"`
	System      System    `json:"system"`
}

type sample struct {
	at                time.Time
	processCPU        time.Duration
	processTimeOK     bool
	workingSet        uint64
	workingSetOK      bool
	totalCPU, idleCPU uint64
	systemTimeOK      bool
	memory            Memory
	memoryOK          bool
}

type Sampler struct {
	mu                sync.Mutex
	now               func() time.Time
	read              func() sample
	pid, logicalCPUs  int
	previous, current sample
}

func NewSampler() *Sampler {
	return &Sampler{now: time.Now, read: readResources, pid: os.Getpid(), logicalCPUs: runtime.NumCPU()}
}

// Snapshot reuses a recent sample for concurrent consumers. CPU load needs
// two samples. Missing metrics are omitted rather than reported as zero.
func (s *Sampler) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.current.at.IsZero() || now.Sub(s.current.at) >= sampleInterval {
		s.previous, s.current = s.current, s.read()
		s.current.at = now
	}
	current, previous := s.current, s.previous
	result := Snapshot{SampledAt: current.at.UTC(), LogicalCPUs: s.logicalCPUs, Process: Process{ID: s.pid}}
	if current.workingSetOK {
		result.Process.WorkingSetBytes = &current.workingSet
	}
	if current.memoryOK {
		result.System.Memory = &current.memory
	}
	if current.processTimeOK {
		seconds := current.processCPU.Seconds()
		result.Process.CPUSeconds = &seconds
	}
	elapsed := current.at.Sub(previous.at).Seconds()
	if current.processTimeOK && previous.processTimeOK && current.processCPU >= previous.processCPU && elapsed > 0 {
		load := 100 * (current.processCPU - previous.processCPU).Seconds() / (float64(s.logicalCPUs) * elapsed)
		load = min(load, 100)
		result.Process.CPUPercent = &load
	}
	if current.systemTimeOK && previous.systemTimeOK && current.totalCPU > previous.totalCPU && current.idleCPU >= previous.idleCPU {
		total := current.totalCPU - previous.totalCPU
		idle := min(current.idleCPU-previous.idleCPU, total)
		load := 100 * float64(total-idle) / float64(total)
		result.System.CPUPercent = &load
	}
	return result
}
