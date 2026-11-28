package hoststats

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"runtime/pprof"
	"sync"
	"time"
)

const (
	cpuProfileMinDuration = time.Second
	cpuProfileMaxDuration = 15 * time.Second
	cpuProfileMaxBytes    = 4 << 20
	cpuProfileCooldown    = 30 * time.Second
	cpuProfileRetention   = 5 * time.Minute
)

const (
	CPUProfileStarting  = "starting"
	CPUProfileCapturing = "capturing"
	CPUProfileStopping  = "stopping"
	CPUProfileReady     = "ready"
	CPUProfileFailed    = "failed"
)

var (
	ErrCPUProfileDuration = errors.New("CPU profile duration must be a whole number of seconds between 1 and 15")
	ErrCPUProfileBusy     = errors.New("CPU profile capture already in progress")
	ErrCPUProfileCooldown = errors.New("CPU profile capture cooldown")
	ErrCPUProfileNotFound = errors.New("CPU profile capture not found")
	ErrCPUProfileNotReady = errors.New("CPU profile artifact unavailable")
	ErrCPUProfileClosed   = errors.New("CPU profiling has stopped")
	errCPUProfileLimit    = errors.New("CPU profile exceeds the output limit")
)

type CPUProfileCapture struct {
	ID              string    `json:"id"`
	State           string    `json:"state"`
	DurationSeconds int       `json:"duration_seconds"`
	StartedAt       time.Time `json:"started_at,omitzero"`
	FinishedAt      time.Time `json:"finished_at,omitzero"`
	ExpiresAt       time.Time `json:"expires_at,omitzero"`
	SizeBytes       int       `json:"size_bytes,omitempty"`
	Error           string    `json:"error,omitempty"`
}

type cpuProfileRun struct {
	capture CPUProfileCapture
	stop    chan struct{}
	done    chan struct{}
	data    []byte
}

func (r *cpuProfileRun) active() bool {
	return r.capture.State == CPUProfileStarting || r.capture.State == CPUProfileCapturing || r.capture.State == CPUProfileStopping
}

func (r *cpuProfileRun) requestStop() {
	if r.capture.State == CPUProfileStarting || r.capture.State == CPUProfileCapturing {
		r.capture.State = CPUProfileStopping
		close(r.stop)
	}
}

// CPUProfiler manages an asynchronous capture of this process and the latest
// result. Reserve and Begin bracket the caller's durable authorization audit.
type CPUProfiler struct {
	mu          sync.Mutex
	pending     *cpuProfileRun
	current     *cpuProfileRun
	expiry      *time.Timer
	nextStartAt time.Time
	closed      bool

	now   func() time.Time
	start func(io.Writer) error
	stop  func()
}

func NewCPUProfiler() *CPUProfiler {
	return &CPUProfiler{now: time.Now, start: pprof.StartCPUProfile, stop: pprof.StopCPUProfile}
}

// Reserve prevents a concurrent start while the caller records the audit.
func (p *CPUProfiler) Reserve(duration time.Duration) (CPUProfileCapture, error) {
	if duration < cpuProfileMinDuration || duration > cpuProfileMaxDuration || duration%time.Second != 0 {
		return CPUProfileCapture{}, ErrCPUProfileDuration
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return CPUProfileCapture{}, ErrCPUProfileClosed
	}
	now := p.now()
	p.expireLocked(now)
	if p.pending != nil || p.current != nil && p.current.active() {
		return CPUProfileCapture{}, ErrCPUProfileBusy
	}
	if now.Before(p.nextStartAt) {
		return CPUProfileCapture{}, ErrCPUProfileCooldown
	}
	capture := CPUProfileCapture{ID: rand.Text(), State: CPUProfileStarting, DurationSeconds: int(duration / time.Second)}
	p.pending = &cpuProfileRun{capture: capture, stop: make(chan struct{}), done: make(chan struct{})}
	return capture, nil
}

// Begin starts an accepted reservation. The worker lives independently of the
// initiating request and owns any runtime profile it successfully starts.
func (p *CPUProfiler) Begin(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.pending == nil || p.pending.capture.ID != id {
		return
	}
	p.dropCurrentLocked()
	run := p.pending
	p.current, p.pending = run, nil
	p.nextStartAt = p.now().Add(cpuProfileCooldown)
	go p.capture(run)
}

// CancelReservation releases a reservation whose audit did not commit.
func (p *CPUProfiler) CancelReservation(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending != nil && p.pending.capture.ID == id {
		p.pending = nil
	}
}

func (p *CPUProfiler) Stop(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	run, err := p.findLocked(id)
	if err != nil {
		return err
	}
	run.requestStop()
	return nil
}

func (p *CPUProfiler) Check(id string) (CPUProfileCapture, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	run, err := p.findLocked(id)
	if err != nil {
		return CPUProfileCapture{}, err
	}
	return run.capture, nil
}

func (p *CPUProfiler) Status() (capture *CPUProfileCapture, nextStartAt time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expireLocked(p.now())
	if run := p.current; run != nil {
		copy := run.capture
		capture = &copy
	}
	return capture, p.nextStartAt.UTC()
}

func (p *CPUProfiler) Artifact(id string) (*bytes.Reader, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	run, err := p.findLocked(id)
	if err != nil {
		return nil, err
	}
	if run.capture.State != CPUProfileReady {
		return nil, ErrCPUProfileNotReady
	}
	return bytes.NewReader(run.data), nil
}

func (p *CPUProfiler) Close(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	p.pending = nil
	run := p.current
	if run == nil || !run.active() {
		p.dropCurrentLocked()
		p.mu.Unlock()
		return nil
	}
	run.requestStop()
	p.mu.Unlock()
	select {
	case <-run.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *CPUProfiler) findLocked(id string) (*cpuProfileRun, error) {
	if p.closed {
		return nil, ErrCPUProfileClosed
	}
	p.expireLocked(p.now())
	run := p.current
	if run == nil || run.capture.ID != id {
		return nil, ErrCPUProfileNotFound
	}
	return run, nil
}

func (p *CPUProfiler) expireLocked(now time.Time) {
	if p.current != nil && !p.current.capture.ExpiresAt.IsZero() && !now.Before(p.current.capture.ExpiresAt) {
		p.dropCurrentLocked()
	}
}

func (p *CPUProfiler) dropCurrentLocked() {
	p.current = nil
	if p.expiry != nil {
		p.expiry.Stop()
		p.expiry = nil
	}
}

func (p *CPUProfiler) capture(run *cpuProfileRun) {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		p.finish(run, nil, "")
		return
	}
	var output cpuProfileBuffer
	if err := p.start(&output); err != nil {
		p.finish(run, nil, "runtime_unavailable")
		return
	}
	p.mu.Lock()
	run.capture.StartedAt = p.now().UTC()
	if run.capture.State == CPUProfileStarting {
		run.capture.State = CPUProfileCapturing
	}
	duration := time.Duration(run.capture.DurationSeconds) * time.Second
	p.mu.Unlock()
	timer := time.NewTimer(duration)
	select {
	case <-timer.C:
	case <-run.stop:
	}
	timer.Stop()
	p.mu.Lock()
	run.requestStop()
	p.mu.Unlock()
	p.stop()
	// StopCPUProfile waits for the runtime writer, including its gzip trailer.
	switch {
	case output.exceeded:
		p.finish(run, nil, "profile_too_large")
	case len(output.data) == 0:
		p.finish(run, nil, "profile_empty")
	default:
		p.finish(run, output.data, "")
	}
}

func (p *CPUProfiler) finish(run *cpuProfileRun, data []byte, failure string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer close(run.done)
	if p.closed {
		p.dropCurrentLocked()
		return
	}
	finished := p.now().UTC()
	run.capture.FinishedAt, run.capture.ExpiresAt = finished, finished.Add(cpuProfileRetention)
	run.capture.State = CPUProfileReady
	run.capture.SizeBytes = len(data)
	run.data = data
	if failure != "" {
		run.capture.State = CPUProfileFailed
		run.capture.Error = failure
	}
	id := run.capture.ID
	p.expiry = time.AfterFunc(cpuProfileRetention, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.current != nil && p.current.capture.ID == id {
			p.dropCurrentLocked()
		}
	})
}

type cpuProfileBuffer struct {
	data     []byte
	exceeded bool
}

func (b *cpuProfileBuffer) Write(data []byte) (int, error) {
	if b.exceeded || len(data) > cpuProfileMaxBytes-len(b.data) {
		b.exceeded = true
		return 0, errCPUProfileLimit
	}
	length := len(b.data) + len(data)
	if length > cap(b.data) {
		capacity := min(cpuProfileMaxBytes, max(4096, 2*cap(b.data), length))
		grown := make([]byte, len(b.data), capacity)
		copy(grown, b.data)
		b.data = grown
	}
	b.data = append(b.data, data...)
	return len(data), nil
}
