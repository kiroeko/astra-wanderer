package backend

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

// RoomHost owns the running ingress and authority lease for an assembled Rooms.
// The composition root still owns its app workers, TLS policy and resources.
type RoomHost struct {
	rooms  *Rooms
	server *http.Server

	ended      context.Context
	markEnded  context.CancelCauseFunc
	stopUDP    context.CancelFunc
	stopLease  context.CancelFunc
	ingress    sync.WaitGroup
	lease      sync.WaitGroup
	mu         sync.Mutex
	workerErr  error
	draining   bool
	drainUntil time.Time
}

// StartHost starts HTTP and UDP after the caller's persistence preparation.
// A role without a UDP server only needs HTTP readiness.
func (r *Rooms) StartHost(ctx context.Context, listener net.Listener, server *http.Server,
	serveHTTP func(net.Listener) error, logger *slog.Logger,
) (_ *RoomHost, startErr error) {
	runtime := context.WithoutCancel(ctx)
	networkCtx, stopUDP := context.WithCancel(runtime)
	leaseCtx, stopLease := context.WithCancel(runtime)
	ended, markEnded := context.WithCancelCause(runtime)
	h := &RoomHost{rooms: r, server: server, stopUDP: stopUDP, stopLease: stopLease, ended: ended, markEnded: markEnded}
	defer func() {
		if startErr != nil {
			startErr = errors.Join(startErr, h.FinishShutdown(nil, nil))
		}
	}()

	accepting := make(chan struct{})
	h.run(&h.ingress, "HTTP ingress", func() error {
		err := serveHTTP(&hostStartupListener{Listener: listener, accepting: accepting})
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	})
	if r.network != nil {
		h.run(&h.ingress, "UDP ingress", func() error { return r.network.Run(networkCtx) })
	}
	startup, finish := context.WithTimeout(ctx, 10*time.Second)
	defer finish()
	cancelOnExit := context.AfterFunc(ended, finish)
	defer cancelOnExit()
	if err := h.waitReady(startup, accepting); err != nil {
		return nil, err
	}
	if r.network != nil {
		if err := h.waitReady(startup, r.network.Ready()); err != nil {
			return nil, err
		}
	}
	if r.directory != nil {
		if err := r.PublishHost(startup); err != nil {
			return nil, fmt.Errorf("publish room host: %w", err)
		}
		h.run(&h.lease, "host lease", func() error { return r.RunHostLease(leaseCtx, logger) })
	}
	if err := context.Cause(ended); err != nil {
		return nil, err
	}
	return h, nil
}

func (h *RoomHost) waitReady(ctx context.Context, ready <-chan struct{}) error {
	select {
	case <-h.ended.Done():
	case <-ctx.Done():
	case <-ready:
	}
	if err := context.Cause(h.ended); err != nil {
		return err
	}
	return ctx.Err()
}

func (h *RoomHost) Done() <-chan struct{} { return h.ended.Done() }

func (h *RoomHost) run(group *sync.WaitGroup, name string, run func() error) {
	group.Go(func() {
		err := run()
		if err != nil {
			err = fmt.Errorf("%s: %w", name, err)
			h.mu.Lock()
			h.workerErr = errors.Join(h.workerErr, err)
			h.mu.Unlock()
		}
		h.markEnded(err)
	})
}

// BeginShutdown closes allocation before the application runs shutdown hooks.
// The active transport, rooms and lease remain available during the grace period.
func (h *RoomHost) BeginShutdown(grace time.Duration) error {
	if h.draining {
		return nil
	}
	h.draining = true
	if grace > 0 && h.rooms.network != nil && h.rooms.LeaseActive() && h.ended.Err() == nil {
		h.drainUntil = time.Now().Add(grace)
	}
	ctx, finish := context.WithTimeout(context.Background(), 3*time.Second)
	defer finish()
	if err := h.rooms.BeginShutdown(ctx, h.drainUntil); err != nil {
		h.drainUntil = time.Time{}
		return err
	}
	return nil
}

// FinishShutdown waits for room drain, closes ingress and releases the lease
// after the application has settled its rooms. Call it once from the owner.
func (h *RoomHost) FinishShutdown(beforeClose func(), settle func() error) error {
	result := h.BeginShutdown(0)
	if wait := time.Until(h.drainUntil); wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-h.ended.Done():
		}
		timer.Stop()
	}
	if beforeClose != nil {
		beforeClose()
	}
	ctx, finish := context.WithTimeout(context.Background(), 5*time.Second)
	if err := h.server.Shutdown(ctx); err != nil {
		result = errors.Join(result, err, h.server.Close())
	}
	finish()
	h.stopUDP()
	h.ingress.Wait()
	if settle != nil {
		result = errors.Join(result, settle())
	}
	h.stopLease()
	h.lease.Wait()
	release, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return errors.Join(result, h.workerErr, h.rooms.ReleaseHost(release))
}

type hostStartupListener struct {
	net.Listener
	accepting chan struct{}
}

func (l *hostStartupListener) Accept() (net.Conn, error) {
	if l.accepting != nil {
		close(l.accepting)
		l.accepting = nil
	}
	return l.Listener.Accept()
}
