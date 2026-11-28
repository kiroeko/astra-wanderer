package backend

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/hoststats"
)

const hostCPUProfilePermission = "hosts.profile"

var (
	errHostCPUProfileDisabled    = &HTTPError{Status: http.StatusConflict, Code: "cpu_profile_disabled", Message: "CPU profiling is disabled on this node"}
	errHostCPUProfileBusy        = &HTTPError{Status: http.StatusConflict, Code: "cpu_profile_busy", Message: "This node is already taking a CPU profile"}
	errHostCPUProfileCooldown    = &HTTPError{Status: http.StatusTooManyRequests, Code: "cpu_profile_cooldown", Message: "Wait for the CPU profiling cooldown"}
	errHostCPUProfileNotReady    = &HTTPError{Status: http.StatusConflict, Code: "cpu_profile_not_ready", Message: "The requested CPU profile is not available for this operation"}
	errHostCPUProfileUnavailable = &HTTPError{Status: http.StatusServiceUnavailable, Code: "cpu_profile_unavailable", Message: "CPU profiling is unavailable while the node stops"}
)

type hostCPUProfileStatus struct {
	Enabled     bool                         `json:"enabled"`
	Node        string                       `json:"node"`
	PID         int                          `json:"pid"`
	Capture     *hoststats.CPUProfileCapture `json:"capture,omitempty"`
	NextStartAt time.Time                    `json:"next_start_at,omitzero"`
}

type hostCPUProfileReceipt struct {
	Node    string                      `json:"node"`
	PID     int                         `json:"pid"`
	Capture hoststats.CPUProfileCapture `json:"capture"`
}

type hostCPUProfileAudit struct {
	CaptureID       string `json:"capture_id,omitempty"`
	PID             int    `json:"pid,omitempty"`
	DurationSeconds int    `json:"duration_seconds,omitempty"`
	SizeBytes       int64  `json:"size_bytes,omitempty"`
}

func (a *API) registerHostCPUProfiles() {
	const path = "/v1/admin/nodes/{node}/cpu-profile"
	a.operator("GET "+path, hostCPUProfilePermission, a.hostCPUProfile)
	a.operator("POST "+path, hostCPUProfilePermission, a.startHostCPUProfile)
	a.operator("POST "+path+"/{capture}/stop", hostCPUProfilePermission, a.stopHostCPUProfile)
	a.operator("GET "+path+"/{capture}/download", hostCPUProfilePermission, a.downloadHostCPUProfile)
}

func (a *API) routeHostCPUProfile(w http.ResponseWriter, r *http.Request) (bool, error) {
	node := r.PathValue("node")
	if !ValidKey(node, 64) || r.URL.RawQuery != "" {
		return false, ErrInvalid
	}
	w.Header().Set("Cache-Control", "no-store")
	return a.routeHost(w, r, node)
}

func (a *API) hostCPUProfile(w http.ResponseWriter, r *http.Request, _ Identity) error {
	if forwarded, err := a.routeHostCPUProfile(w, r); forwarded || err != nil {
		return err
	}
	status := hostCPUProfileStatus{Enabled: a.cpuProfiler != nil, Node: a.rooms.node.ID, PID: os.Getpid()}
	if a.cpuProfiler != nil {
		status.Capture, status.NextStartAt = a.cpuProfiler.Status()
	}
	return Respond(w, status, nil)
}

func (a *API) startHostCPUProfile(w http.ResponseWriter, r *http.Request, actor Identity) error {
	if forwarded, err := a.routeHostCPUProfile(w, r); forwarded || err != nil {
		return err
	}
	if a.cpuProfiler == nil {
		return errHostCPUProfileDisabled
	}
	var input struct {
		DurationSeconds *int   `json:"duration_seconds"`
		Reason          string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	duration := 5
	if input.DurationSeconds != nil {
		duration = *input.DurationSeconds
	}
	if duration < 1 || duration > 15 {
		return ErrInvalid
	}
	guard, err := hostCPUProfileGuard(r, actor)
	if err != nil {
		return err
	}
	details := hostCPUProfileAudit{DurationSeconds: duration}
	node, pid := a.rooms.node.ID, os.Getpid()
	reserved := ""
	receipt, err := recordOperatorChange(r.Context(), a.store, actor, hostCPUProfilePermission,
		r.Header.Get("Idempotency-Key"), "start_host_cpu_profile", node, input.Reason, &details,
		func(*sql.Tx) (hostCPUProfileReceipt, error) {
			capture, err := a.cpuProfiler.Reserve(time.Duration(duration) * time.Second)
			if err != nil {
				return hostCPUProfileReceipt{}, err
			}
			reserved = capture.ID
			details.CaptureID, details.PID = capture.ID, pid
			return hostCPUProfileReceipt{Node: node, PID: pid, Capture: capture}, nil
		}, guard)
	if err != nil {
		if reserved != "" {
			a.cpuProfiler.CancelReservation(reserved)
		}
		if errors.Is(err, hoststats.ErrCPUProfileCooldown) {
			_, next := a.cpuProfiler.Status()
			seconds := int((time.Until(next) + time.Second - 1) / time.Second)
			w.Header().Set("Retry-After", strconv.Itoa(max(1, seconds)))
		}
		return hostCPUProfileError(err)
	}
	if reserved != "" {
		a.cpuProfiler.Begin(reserved)
	}
	writeJSON(w, http.StatusAccepted, receipt)
	return nil
}

func (a *API) stopHostCPUProfile(w http.ResponseWriter, r *http.Request, actor Identity) error {
	if forwarded, err := a.routeHostCPUProfile(w, r); forwarded || err != nil {
		return err
	}
	if a.cpuProfiler == nil {
		return errHostCPUProfileDisabled
	}
	id := r.PathValue("capture")
	if !validOperatorID(id) {
		return ErrInvalid
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	guard, err := hostCPUProfileGuard(r, actor)
	if err != nil {
		return err
	}
	details := hostCPUProfileAudit{CaptureID: id}
	node, pid := a.rooms.node.ID, os.Getpid()
	signal := false
	receipt, err := recordOperatorChange(r.Context(), a.store, actor, hostCPUProfilePermission,
		r.Header.Get("Idempotency-Key"), "stop_host_cpu_profile", node, input.Reason, &details,
		func(*sql.Tx) (hostCPUProfileReceipt, error) {
			capture, err := a.cpuProfiler.Check(id)
			if err != nil {
				return hostCPUProfileReceipt{}, err
			}
			if capture.State != hoststats.CPUProfileStarting && capture.State != hoststats.CPUProfileCapturing {
				return hostCPUProfileReceipt{}, errHostCPUProfileNotReady
			}
			signal = true
			details.PID = pid
			capture.State = hoststats.CPUProfileStopping
			return hostCPUProfileReceipt{Node: node, PID: pid, Capture: capture}, nil
		}, guard)
	if err != nil {
		return hostCPUProfileError(err)
	}
	if signal {
		// The deadline or shutdown may have completed collection while the
		// stop audit was committing. An old ID can never stop a newer capture.
		_ = a.cpuProfiler.Stop(id)
	}
	writeJSON(w, http.StatusAccepted, receipt)
	return nil
}

func (a *API) downloadHostCPUProfile(w http.ResponseWriter, r *http.Request, actor Identity) error {
	if forwarded, err := a.routeHostCPUProfile(w, r); forwarded || err != nil {
		return err
	}
	if a.cpuProfiler == nil {
		return errHostCPUProfileDisabled
	}
	id := r.PathValue("capture")
	if !validOperatorID(id) {
		return ErrInvalid
	}
	guard, err := hostCPUProfileGuard(r, actor)
	if err != nil {
		return err
	}
	ctx := r.Context()
	node, pid := a.rooms.node.ID, os.Getpid()
	file, err := InTx(ctx, a.store, func(tx *sql.Tx) (*bytes.Reader, error) {
		if err := guard(tx); err != nil {
			return nil, err
		}
		file, err := a.cpuProfiler.Artifact(id)
		if err != nil {
			return nil, err
		}
		return file, writeCompletedAudit(ctx, tx, actor.ID, "download_host_cpu_profile", node,
			hostCPUProfileAudit{CaptureID: id, PID: pid, SizeBytes: file.Size()})
	})
	if err != nil {
		return hostCPUProfileError(err)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="astra-cpu-%s-%d-%s.pprof"`, node, pid, id))
	w.Header().Set("Content-Length", strconv.FormatInt(file.Size(), 10))
	if _, err := io.Copy(w, file); err != nil {
		a.logger.Warn("CPU profile download interrupted", "node", node, "error", err)
	}
	return nil
}

func hostCPUProfileGuard(r *http.Request, actor Identity) (func(*sql.Tx) error, error) {
	_, bearer, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	access, valid := tokenHash(bearer)
	if !valid {
		return nil, ErrUnauthorized
	}
	ctx := r.Context()
	return func(tx *sql.Tx) error {
		if err := lockAccounts(ctx, tx, actor.ID); err != nil {
			return err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, hostCPUProfilePermission); err != nil {
			return err
		}
		return lockAccessSession(ctx, tx, actor, access)
	}, nil
}

func hostCPUProfileError(err error) error {
	switch {
	case errors.Is(err, hoststats.ErrCPUProfileBusy):
		return errHostCPUProfileBusy
	case errors.Is(err, hoststats.ErrCPUProfileCooldown):
		return errHostCPUProfileCooldown
	case errors.Is(err, hoststats.ErrCPUProfileNotFound):
		return ErrNotFound
	case errors.Is(err, hoststats.ErrCPUProfileNotReady):
		return errHostCPUProfileNotReady
	case errors.Is(err, hoststats.ErrCPUProfileClosed):
		return errHostCPUProfileUnavailable
	default:
		return err
	}
}

func (a *API) CloseCPUProfiler(ctx context.Context) error {
	if a.cpuProfiler == nil {
		return nil
	}
	return a.cpuProfiler.Close(ctx)
}
