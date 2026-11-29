package backend

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type characterTransition struct {
	held chan struct{}
	refs int
}

type characterTransitions struct {
	mu    sync.Mutex
	gates map[string]*characterTransition
}

func (t *characterTransitions) reference(id string) *characterTransition {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.gates == nil {
		t.gates = make(map[string]*characterTransition)
	}
	gate := t.gates[id]
	if gate == nil {
		gate = &characterTransition{held: make(chan struct{}, 1)}
		t.gates[id] = gate
	}
	gate.refs++
	return gate
}

func (t *characterTransitions) unreference(id string, gate *characterTransition) {
	t.mu.Lock()
	defer t.mu.Unlock()
	gate.refs--
	if gate.refs == 0 {
		delete(t.gates, id)
	}
}

// lockCharacterTransitions serializes local seat changes for the same
// principals. The shared barrier lets host shutdown and exclusive recovery
// stop all transitions. The placement index has its own short lock.
func (r *Rooms) lockCharacterTransitions(ctx context.Context, wait bool, ids ...string) (func(), error) {
	if wait {
		r.admitMu.RLock()
	} else if !r.admitMu.TryRLock() {
		return nil, netcode.ErrRoomBusy
	}
	ordered := slices.Clone(ids)
	slices.Sort(ordered)
	ordered = slices.Compact(ordered)
	held := make([]*characterTransition, 0, len(ordered))
	release := func() {
		for index := len(held) - 1; index >= 0; index-- {
			gate := held[index]
			<-gate.held
			r.characterTransitions.unreference(ordered[index], gate)
		}
		r.admitMu.RUnlock()
	}
	for _, id := range ordered {
		gate := r.characterTransitions.reference(id)
		var err error
		if wait {
			select {
			case gate.held <- struct{}{}:
			case <-ctx.Done():
				err = ctx.Err()
			}
		} else {
			select {
			case gate.held <- struct{}{}:
			default:
				err = netcode.ErrRoomBusy
			}
		}
		if err != nil {
			r.characterTransitions.unreference(id, gate)
			release()
			return nil, err
		}
		held = append(held, gate)
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (r *Rooms) placementOf(character string) placement {
	r.placementMu.RLock()
	defer r.placementMu.RUnlock()
	return r.placements[character]
}

func (r *Rooms) setPlacement(character string, placed placement) {
	r.placementMu.Lock()
	defer r.placementMu.Unlock()
	r.placements[character] = placed
}

func (r *Rooms) deletePlacement(character string) {
	r.placementMu.Lock()
	defer r.placementMu.Unlock()
	delete(r.placements, character)
}

func (r *Rooms) placementSnapshot() map[string]placement {
	r.placementMu.RLock()
	defer r.placementMu.RUnlock()
	return maps.Clone(r.placements)
}

// An admission is visible to revocation before it reads a session generation
// from PostgreSQL. The caller holds the corresponding transition guards.
func (r *Rooms) trackAdmissions(characters []Character) func() {
	r.placementMu.Lock()
	if r.pendingAdmissions == nil {
		r.pendingAdmissions = make(map[string]string)
	}
	for _, character := range characters {
		r.pendingAdmissions[character.ID] = character.AccountID
	}
	r.placementMu.Unlock()
	return func() {
		r.placementMu.Lock()
		defer r.placementMu.Unlock()
		for _, character := range characters {
			delete(r.pendingAdmissions, character.ID)
		}
	}
}

func (r *Rooms) placementAccounts() map[string]string {
	r.placementMu.RLock()
	defer r.placementMu.RUnlock()
	accounts := make(map[string]string, len(r.placements)+len(r.pendingAdmissions))
	maps.Copy(accounts, r.pendingAdmissions)
	for character, placed := range r.placements {
		accounts[character] = placed.account
	}
	return accounts
}
