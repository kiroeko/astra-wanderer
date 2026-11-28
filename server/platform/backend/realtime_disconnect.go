package backend

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type RealtimeDisconnectReason netcode.SeatLeaveReason

const (
	DisconnectSessionRequested   RealtimeDisconnectReason = RealtimeDisconnectReason(netcode.SeatSessionDisconnected)
	DisconnectSessionMaintenance RealtimeDisconnectReason = RealtimeDisconnectReason(netcode.SeatSessionMaintenance)
)

func (r RealtimeDisconnectReason) valid() bool {
	return r == DisconnectSessionRequested || r == DisconnectSessionMaintenance
}

type RealtimeDisconnectResult struct {
	SSE int // Captured physical subscriptions, not delivery acknowledgements.
	GNS int // Captured physical room links, not logical seats.
}

type realtimeDisconnectCause struct{ reason RealtimeDisconnectReason }

func (c realtimeDisconnectCause) Error() string { return string(c.reason) }

type realtimeSessionTarget struct {
	Account string `json:"account_id"`
	Session string `json:"session_id"`
}

func (t realtimeSessionTarget) valid() bool {
	return ValidKey(t.Account, 64) && ValidKey(t.Session, 64)
}

type realtimeHTTPRegistry struct {
	mu    sync.Mutex
	links map[string]realtimeHTTPLink
}

type realtimeHTTPLink struct {
	owner  realtimeSessionTarget
	cancel context.CancelCauseFunc
}

func (r *realtimeHTTPRegistry) register(id string, owner Identity, cancel context.CancelCauseFunc) func() {
	r.mu.Lock()
	if r.links == nil {
		r.links = make(map[string]realtimeHTTPLink)
	}
	r.links[id] = realtimeHTTPLink{realtimeSessionTarget{owner.ID, owner.SessionID}, cancel}
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.links, id)
		r.mu.Unlock()
	}
}

func (r *realtimeHTTPRegistry) capture(owner realtimeSessionTarget) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []string
	for id, link := range r.links {
		if link.owner == owner {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (r *realtimeHTTPRegistry) disconnect(owner realtimeSessionTarget, ids []string, reason RealtimeDisconnectReason) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range ids {
		if link, ok := r.links[id]; ok && link.owner == owner {
			link.cancel(realtimeDisconnectCause{reason})
		}
	}
}

type realtimeGNSLink struct {
	Room      string                `json:"room"`
	Epoch     uint64                `json:"epoch"`
	Character string                `json:"character"`
	Link      netcode.ConnectedLink `json:"link"`
}

type realtimeDisconnectTargets struct {
	SSE []string          `json:"sse,omitempty"`
	GNS []realtimeGNSLink `json:"gns,omitempty"`
}

func (t realtimeDisconnectTargets) empty() bool { return len(t.SSE)+len(t.GNS) == 0 }

func (r *Rooms) sessionSeatLinks(ctx context.Context, owner realtimeSessionTarget) ([]realtimeGNSLink, error) {
	if !r.admitMu.TryLock() {
		return nil, netcode.ErrRoomBusy
	}
	placements := make(map[string]*netcode.Room)
	for id, placed := range r.placements {
		if placed.account == owner.Account && placed.access.session == owner.Session {
			placements[id] = placed.room
		}
	}
	r.admitMu.Unlock()
	links := make([]realtimeGNSLink, 0, len(placements))
	for _, id := range slices.Sorted(maps.Keys(placements)) {
		room := placements[id]
		link, err := room.ConnectedLink(ctx, id)
		if errors.Is(err, netcode.ErrRoomClosed) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if link.Version != 0 {
			links = append(links, realtimeGNSLink{room.Name(), room.Epoch(), id, link})
		}
	}
	return links, nil
}

func (r *Rooms) disconnectSessionLinks(ctx context.Context, owner realtimeSessionTarget, links []realtimeGNSLink, reason RealtimeDisconnectReason) error {
	var failures []error
	for _, link := range links {
		if !r.admitMu.TryLock() {
			failures = append(failures, netcode.ErrRoomBusy)
			break
		}
		placed := r.placements[link.Character]
		r.admitMu.Unlock()
		room := placed.room
		if room == nil || placed.account != owner.Account || placed.access.session != owner.Session ||
			room.Name() != link.Room || room.Epoch() != link.Epoch {
			continue
		}
		if err := room.DisconnectLink(ctx, link.Character, link.Link, netcode.SeatLeaveReason(reason)); err != nil && !errors.Is(err, netcode.ErrRoomClosed) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

const realtimeDisconnectPath = "/internal/v1/realtime/disconnect-capture"
const maxRealtimeDisconnectHosts = 64

type realtimeDisconnectCapture struct {
	Owner       realtimeSessionTarget `json:"owner"`
	Incarnation string                `json:"incarnation"`
}

func (a *API) registerRealtimeDisconnectRouting() {
	d := a.rooms.directory
	if d == nil {
		return
	}
	a.handle("POST "+realtimeDisconnectPath, func(w http.ResponseWriter, r *http.Request) error {
		if !d.authenticated(r) {
			return ErrForbidden
		}
		var input realtimeDisconnectCapture
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		if !input.Owner.valid() || input.Incarnation != d.incarnation {
			return ErrInvalid
		}
		targets, err := a.captureRealtimeConnections(r.Context(), input.Owner)
		return Respond(w, targets, err)
	})
}

func (a *API) captureRealtimeConnections(ctx context.Context, owner realtimeSessionTarget) (realtimeDisconnectTargets, error) {
	if !a.rooms.LeaseActive() {
		return realtimeDisconnectTargets{}, errHostUnavailable
	}
	links, err := a.rooms.sessionSeatLinks(ctx, owner)
	return realtimeDisconnectTargets{SSE: a.realtimeHTTP.capture(owner), GNS: links}, err
}

type realtimeDisconnectHost struct {
	node        Node
	incarnation string
	targets     realtimeDisconnectTargets
}

// DisconnectRealtimeSession asks the authoritative hosts to cut the captured
// physical connections of one game login. Reconnects after local capture have
// fresh identities. HTTP credentials, reservations and seat resume stay valid.
// Call from outside the room tick and its synchronous callbacks.
func (a *API) DisconnectRealtimeSession(ctx context.Context, account, session string, reason RealtimeDisconnectReason) (RealtimeDisconnectResult, error) {
	owner := realtimeSessionTarget{account, session}
	if !owner.valid() || !reason.valid() {
		return RealtimeDisconnectResult{}, ErrInvalid
	}
	work, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	if err := checkRealtimeDisconnectSession(work, a.store.db, owner); err != nil {
		return RealtimeDisconnectResult{}, err
	}
	directory := a.rooms.directory
	if directory == nil {
		targets, err := a.captureRealtimeConnections(work, owner)
		if err != nil {
			return RealtimeDisconnectResult{}, err
		}
		a.realtimeHTTP.disconnect(owner, targets.SSE, reason)
		err = a.rooms.disconnectSessionLinks(work, owner, targets.GNS, reason)
		return RealtimeDisconnectResult{len(targets.SSE), len(targets.GNS)}, err
	}
	if !directory.active() {
		return RealtimeDisconnectResult{}, errHostUnavailable
	}
	hosts, err := a.store.realtimeDisconnectHosts(work)
	if err != nil {
		return RealtimeDisconnectResult{}, err
	}
	if err := a.captureRealtimeDisconnectHosts(work, directory, hosts, owner); err != nil {
		return RealtimeDisconnectResult{}, err
	}
	hosts = slices.DeleteFunc(hosts, func(host realtimeDisconnectHost) bool { return host.targets.empty() })
	return a.store.enqueueRealtimeDisconnect(work, owner, reason, hosts)
}

func (a *API) captureRealtimeDisconnectHosts(ctx context.Context, directory *roomDirectory, hosts []realtimeDisconnectHost, owner realtimeSessionTarget) error {
	for batch := range slices.Chunk(hosts, 8) {
		var calls sync.WaitGroup
		errs := make([]error, len(batch))
		for i := range batch {
			host := &batch[i]
			calls.Go(func() {
				if host.node.ID == directory.node.ID && host.incarnation == directory.incarnation {
					host.targets, errs[i] = a.captureRealtimeConnections(ctx, owner)
				} else {
					host.targets, errs[i] = hostCall[realtimeDisconnectTargets](ctx, directory, host.node, http.MethodPost,
						realtimeDisconnectPath, realtimeDisconnectCapture{owner, host.incarnation})
				}
			})
		}
		calls.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
	}
	return nil
}
