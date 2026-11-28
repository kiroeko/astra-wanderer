package hoststats

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

func TestCPUProfilerReservationAuditAndRetention(t *testing.T) {
	profiler := NewCPUProfiler()
	var clock atomic.Int64
	clock.Store(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	profiler.now = func() time.Time { return time.Unix(0, clock.Load()) }
	flushStarted, release := make(chan struct{}), make(chan struct{})
	doneFlushing := sync.OnceFunc(func() { close(release) })
	defer doneFlushing()
	profiler.start = func(w io.Writer) error { _, err := io.WriteString(w, "profile-data"); return err }
	profiler.stop = func() { close(flushStarted); <-release }
	t.Cleanup(func() { _ = profiler.Close(context.Background()) })

	for _, duration := range []time.Duration{0, time.Second + time.Millisecond, 16 * time.Second} {
		if _, err := profiler.Reserve(duration); !errors.Is(err, ErrCPUProfileDuration) {
			t.Fatalf("accepted invalid duration %s: %v", duration, err)
		}
	}
	reserved, err := profiler.Reserve(15 * time.Second)
	if err != nil || reserved.State != CPUProfileStarting || reserved.DurationSeconds != 15 || reserved.ID == "" {
		t.Fatalf("unexpected reservation: %+v (%v)", reserved, err)
	}
	if _, err := profiler.Reserve(time.Second); !errors.Is(err, ErrCPUProfileBusy) {
		t.Fatalf("concurrent reservation returned %v", err)
	}
	if _, err := profiler.Artifact(reserved.ID); !errors.Is(err, ErrCPUProfileNotFound) {
		t.Fatalf("unaccepted reservation exposed an artifact: %v", err)
	}
	meta, cooldown := profiler.Status()
	if meta != nil || !cooldown.IsZero() {
		t.Fatalf("reservation exposed an uncommitted capture or modified the acceptance clock: %+v, %s", meta, cooldown)
	}
	encoded, err := json.Marshal(reserved)
	if err != nil || bytes.Contains(encoded, []byte("started_at")) || bytes.Contains(encoded, []byte("expires_at")) {
		t.Fatalf("reservation exposed unset timestamps: %s (%v)", encoded, err)
	}
	profiler.CancelReservation("unrelated")
	if _, err := profiler.Reserve(time.Second); !errors.Is(err, ErrCPUProfileBusy) {
		t.Fatalf("another ID canceled the reservation: %v", err)
	}
	profiler.CancelReservation(reserved.ID)
	profiler.Begin(reserved.ID)
	if capture, next := profiler.Status(); capture != nil || !next.IsZero() {
		t.Fatalf("failed audit left active capture or cooldown: %+v, %s", capture, next)
	}
	accepted, err := profiler.Reserve(15 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	profiler.Begin(accepted.ID)
	started := waitCPUProfileState(t, profiler, accepted.ID, CPUProfileCapturing)
	if started.StartedAt.IsZero() || !started.FinishedAt.IsZero() {
		t.Fatalf("active capture timestamps are wrong: %+v", started)
	}
	if err := profiler.Stop(reserved.ID); !errors.Is(err, ErrCPUProfileNotFound) {
		t.Fatalf("stale ID stopped a newer capture: %v", err)
	}
	if err := profiler.Stop(accepted.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-flushStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("stop request did not wake the worker")
	}
	if stopping, err := profiler.Check(accepted.ID); err != nil || stopping.State != CPUProfileStopping {
		t.Fatalf("stop waited for the profile writer: %+v (%v)", stopping, err)
	}
	if err := profiler.Stop(accepted.ID); err != nil {
		t.Fatalf("repeated stop failed: %v", err)
	}
	doneFlushing()
	complete := waitCPUProfileState(t, profiler, accepted.ID, CPUProfileReady)
	if complete.SizeBytes != len("profile-data") || !complete.ExpiresAt.Equal(complete.FinishedAt.Add(cpuProfileRetention)) {
		t.Fatalf("ready capture metadata incomplete: %+v", complete)
	}
	artifact, err := profiler.Artifact(accepted.ID)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(artifact)
	if err != nil || string(body) != "profile-data" {
		t.Fatalf("wrong immutable artifact: %q (%v)", body, err)
	}
	if _, err := profiler.Reserve(time.Second); !errors.Is(err, ErrCPUProfileCooldown) {
		t.Fatalf("accepted a capture during cooldown: %v", err)
	}
	clock.Add(int64(cpuProfileCooldown))
	newer, err := profiler.Reserve(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := profiler.Artifact(accepted.ID); err != nil {
		t.Fatalf("an uncommitted audit hid the previous artifact: %v", err)
	}
	if _, err := profiler.Check(newer.ID); !errors.Is(err, ErrCPUProfileNotFound) {
		t.Fatalf("an uncommitted capture could be checked or stopped: %v", err)
	}
	profiler.CancelReservation(newer.ID)
	if current, _ := profiler.Status(); current == nil || *current != complete {
		t.Fatalf("canceled audit removed an earlier artifact: %+v", current)
	}
	clock.Store(complete.ExpiresAt.UnixNano())
	if _, err := profiler.Artifact(accepted.ID); !errors.Is(err, ErrCPUProfileNotFound) {
		t.Fatalf("expired profile was still available: %v", err)
	}
}

func TestCPUProfilerStartFailureDoesNotStopOthers(t *testing.T) {
	profiler := NewCPUProfiler()
	profiler.start = func(io.Writer) error { return errors.New("private runtime error") }
	var stops atomic.Int32
	profiler.stop = func() { stops.Add(1) }
	t.Cleanup(func() { _ = profiler.Close(context.Background()) })
	capture, err := profiler.Reserve(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	profiler.Begin(capture.ID)
	failed := waitCPUProfileState(t, profiler, capture.ID, CPUProfileFailed)
	if failed.Error != "runtime_unavailable" || !failed.StartedAt.IsZero() || failed.SizeBytes != 0 || stops.Load() != 0 {
		t.Fatalf("incorrect ownership or public failure: %+v, %d stops", failed, stops.Load())
	}
	if _, next := profiler.Status(); next.IsZero() {
		t.Fatal("an accepted runtime failure bypassed cooldown")
	}
}

func TestCPUProfilerSerializesConcurrentReservations(t *testing.T) {
	profiler := NewCPUProfiler()
	const callers = 24
	start := make(chan struct{})
	results := make(chan error, callers)
	for range callers {
		go func() {
			<-start
			_, err := profiler.Reserve(time.Second)
			results <- err
		}()
	}
	close(start)
	accepted := 0
	for range callers {
		switch err := <-results; {
		case err == nil:
			accepted++
		case errors.Is(err, ErrCPUProfileBusy):
		default:
			t.Errorf("concurrent reservation returned %v", err)
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted %d of %d concurrent reservations", accepted, callers)
	}
	if err := profiler.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCPUProfilerDropsOversizedOutput(t *testing.T) {
	profiler := NewCPUProfiler()
	profiler.start = func(w io.Writer) error {
		if _, err := w.Write(make([]byte, cpuProfileMaxBytes)); err != nil {
			return err
		}
		// runtime/pprof's encoder does not return writer failures to Start.
		_, _ = w.Write([]byte{0})
		return nil
	}
	profiler.stop = func() {}
	t.Cleanup(func() { _ = profiler.Close(context.Background()) })
	capture, err := profiler.Reserve(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	profiler.Begin(capture.ID)
	if err := profiler.Stop(capture.ID); err != nil {
		t.Fatal(err)
	}
	failed := waitCPUProfileState(t, profiler, capture.ID, CPUProfileFailed)
	if failed.Error != "profile_too_large" || failed.SizeBytes != 0 {
		t.Fatalf("oversized profile was retained: %+v", failed)
	}
	if _, err := profiler.Artifact(capture.ID); !errors.Is(err, ErrCPUProfileNotReady) {
		t.Fatalf("failed capture exposed a partial artifact: %v", err)
	}
}

func TestCPUProfilerCloseWaitsWithoutBlockingOtherRequests(t *testing.T) {
	profiler := NewCPUProfiler()
	started, release := make(chan struct{}), make(chan struct{})
	allowStart := sync.OnceFunc(func() { close(release) })
	defer allowStart()
	profiler.start = func(io.Writer) error { close(started); <-release; return nil }
	var stops atomic.Int32
	profiler.stop = func() { stops.Add(1) }
	t.Cleanup(func() { _ = profiler.Close(context.Background()) })
	capture, err := profiler.Reserve(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	profiler.Begin(capture.ID)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := profiler.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown did not respect context: %v", err)
	}
	if _, err := profiler.Reserve(time.Second); !errors.Is(err, ErrCPUProfileClosed) {
		t.Fatalf("shutdown accepted another capture: %v", err)
	}
	allowStart()
	if err := profiler.Close(t.Context()); err != nil || stops.Load() != 1 {
		t.Fatalf("closed worker did not release its runtime profile: %d (%v)", stops.Load(), err)
	}
	if latest, _ := profiler.Status(); latest != nil {
		t.Fatalf("shutdown retained process diagnostics: %+v", latest)
	}
}

func TestCPUProfilerWritesCompleteRuntimeProfile(t *testing.T) {
	profiler := NewCPUProfiler()
	t.Cleanup(func() { _ = profiler.Close(context.Background()) })
	capture, err := profiler.Reserve(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	profiler.Begin(capture.ID)
	ready := waitCPUProfileState(t, profiler, capture.ID, CPUProfileReady)
	if ready.FinishedAt.Sub(ready.StartedAt) < time.Second || ready.SizeBytes < 1 || ready.SizeBytes > cpuProfileMaxBytes {
		t.Fatalf("runtime did not record the timed profile: %+v", ready)
	}
	artifact, err := profiler.Artifact(capture.ID)
	if err != nil || artifact.Size() != int64(ready.SizeBytes) {
		t.Fatalf("runtime artifact does not match reported size: %v", err)
	}
	reader, err := gzip.NewReader(artifact)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	profile, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("runtime gzip profile was not finished: %v", err)
	}
	var sampleType, stringTable, duration bool
	for len(profile) != 0 {
		field, _, size := protowire.ConsumeField(profile)
		if size <= 0 {
			t.Fatalf("invalid profile protobuf field: %v", protowire.ParseError(size))
		}
		sampleType = sampleType || field == 1
		stringTable = stringTable || field == 6
		duration = duration || field == 10
		profile = profile[size:]
	}
	if !sampleType || !stringTable || !duration {
		t.Fatal("profile protobuf is missing sampling type, symbols or duration")
	}
}

func waitCPUProfileState(t *testing.T, profiler *CPUProfiler, id, state string) CPUProfileCapture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		capture, err := profiler.Check(id)
		if err != nil {
			t.Fatal(err)
		}
		if capture.State == state {
			return capture
		}
		if capture.State == CPUProfileReady || capture.State == CPUProfileFailed {
			t.Fatalf("wanted profile state %q, got %+v", state, capture)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for profile state %q, last seen %+v", state, capture)
		case <-ticker.C:
		}
	}
}
