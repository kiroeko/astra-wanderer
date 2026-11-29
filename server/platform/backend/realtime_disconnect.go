package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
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
	SSE int `json:"sse"` // Captured physical subscriptions, not delivery acknowledgements.
	GNS int `json:"gns"` // Captured physical room links, not logical seats.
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
	mu           sync.Mutex
	links        map[string]realtimeHTTPLink
	localID      string
	initializeID sync.Once
}

func (r *realtimeHTTPRegistry) incarnation() string {
	r.initializeID.Do(func() { r.localID = rand.Text() })
	return r.localID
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
	links, err := r.accountSessionSeatLinks(ctx, owner.Account, []string{owner.Session})
	return links[owner.Session], err
}

func (r *Rooms) accountSessionSeatLinks(ctx context.Context, account string, sessions []string) (map[string][]realtimeGNSLink, error) {
	if !r.admitMu.TryLock() {
		return nil, netcode.ErrRoomBusy
	}
	placements := make(map[string]placement)
	for id, placed := range r.placements {
		if placed.account == account && slices.Contains(sessions, placed.access.session) {
			placements[id] = placed
		}
	}
	r.admitMu.Unlock()
	links := make(map[string][]realtimeGNSLink)
	for _, id := range slices.Sorted(maps.Keys(placements)) {
		placed := placements[id]
		room := placed.room
		link, err := room.ConnectedLink(ctx, id)
		if errors.Is(err, netcode.ErrRoomClosed) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if link.Version != 0 {
			links[placed.access.session] = append(links[placed.access.session], realtimeGNSLink{room.Name(), room.Epoch(), id, link})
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
	a.registerGameSessionConnectionsRouting(d)
}

func (a *API) captureRealtimeConnections(ctx context.Context, owner realtimeSessionTarget) (realtimeDisconnectTargets, error) {
	if !a.rooms.LeaseActive() {
		return realtimeDisconnectTargets{}, roomdirectory.ErrUnavailable
	}
	links, err := a.rooms.sessionSeatLinks(ctx, owner)
	return realtimeDisconnectTargets{SSE: a.realtimeHTTP.capture(owner), GNS: links}, err
}

type realtimeDisconnectHost struct {
	node        roomdirectory.Node
	incarnation string
	targets     realtimeDisconnectTargets
}

type realtimeDisconnectPlan struct {
	local realtimeDisconnectTargets
	hosts []realtimeDisconnectHost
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
	plan, err := a.planRealtimeDisconnect(work, owner)
	if err != nil {
		return RealtimeDisconnectResult{}, err
	}
	if !plan.local.empty() {
		return a.applyLocalRealtimeDisconnect(work, owner, plan.local, reason)
	}
	if len(plan.hosts) == 0 {
		return RealtimeDisconnectResult{}, nil
	}
	return InTx(work, a.store, func(tx *sql.Tx) (RealtimeDisconnectResult, error) {
		return enqueueRealtimeDisconnect(work, tx, owner, reason, plan.hosts)
	})
}

func (a *API) planRealtimeDisconnect(ctx context.Context, owner realtimeSessionTarget) (realtimeDisconnectPlan, error) {
	if err := checkRealtimeDisconnectSession(ctx, a.store.db, owner); err != nil {
		return realtimeDisconnectPlan{}, err
	}
	directory := a.rooms.directory
	if directory == nil {
		targets, err := a.captureRealtimeConnections(ctx, owner)
		return realtimeDisconnectPlan{local: targets}, err
	}
	if !directory.active() {
		return realtimeDisconnectPlan{}, roomdirectory.ErrUnavailable
	}
	hosts, err := a.store.realtimeDisconnectHosts(ctx)
	if err != nil {
		return realtimeDisconnectPlan{}, err
	}
	if err := a.captureRealtimeDisconnectHosts(ctx, directory, hosts, owner); err != nil {
		return realtimeDisconnectPlan{}, err
	}
	hosts = slices.DeleteFunc(hosts, func(host realtimeDisconnectHost) bool { return host.targets.empty() })
	return realtimeDisconnectPlan{hosts: hosts}, nil
}

func (a *API) applyLocalRealtimeDisconnect(ctx context.Context, owner realtimeSessionTarget, targets realtimeDisconnectTargets, reason RealtimeDisconnectReason) (RealtimeDisconnectResult, error) {
	a.realtimeHTTP.disconnect(owner, targets.SSE, reason)
	err := a.rooms.disconnectSessionLinks(ctx, owner, targets.GNS, reason)
	return RealtimeDisconnectResult{len(targets.SSE), len(targets.GNS)}, err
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
