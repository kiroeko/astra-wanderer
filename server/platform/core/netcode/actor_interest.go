package netcode

import (
	"cmp"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

type actorNeighborhood struct {
	states            []ActorState
	encoded           []*wire.Actor
	events            eventProjection
	eventsReady       bool
	eventsByExclusion map[eventIndexMask]eventProjection
}

// Built lazily for this publication tick. Every seat in a center cell shares
// sorted candidates; a mode's optional per-observer policy is applied afterward.
type actorInterest struct {
	grid    RecordGrid
	buckets map[regionCell][]ActorState
	views   map[regionCell]*actorNeighborhood
}

func (p *actorInterest) neighborhood(actors []ActorState, observer ActorState) *actorNeighborhood {
	if p.buckets == nil {
		p.buckets = make(map[regionCell][]ActorState)
		p.views = make(map[regionCell]*actorNeighborhood)
		for _, a := range actors {
			cell := p.grid.cell(a.Space, a.X, a.Z)
			p.buckets[cell] = append(p.buckets[cell], a)
		}
	}
	center := p.grid.cell(observer.Space, observer.X, observer.Z)
	if view := p.views[center]; view != nil {
		return view
	}
	view := &actorNeighborhood{}
	p.grid.visitCells(center, func(c regionCell) { view.states = append(view.states, p.buckets[c]...) })
	slices.SortFunc(view.states, func(a, b ActorState) int { return cmp.Compare(a.ID, b.ID) })
	p.views[center] = view
	return view
}

func (v *actorNeighborhood) wireActors() []*wire.Actor {
	if v.encoded == nil {
		v.encoded = encodeActors(v.states)
	}
	return v.encoded
}

func (v *actorNeighborhood) projectEvents(room *Room, events []WorldEvent, audience eventAudience, excluded eventIndexMask) eventProjection {
	if excluded != (eventIndexMask{}) {
		// Seats in the same view can authorize different events on this tick.
		if projection, cached := v.eventsByExclusion[excluded]; cached {
			return projection
		}
		projection := room.projectEvents(events, audience, excluded)
		if v.eventsByExclusion == nil {
			v.eventsByExclusion = make(map[eventIndexMask]eventProjection)
		}
		v.eventsByExclusion[excluded] = projection
		return projection
	}
	if !v.eventsReady {
		v.events = room.projectEvents(events, audience, excluded)
		v.eventsReady = true
	}
	return v.events
}

func (r *Room) neighborhoodFor(full *actorNeighborhood, spatial *actorInterest, observer ActorState) *actorNeighborhood {
	if observer.ID == 0 {
		return &actorNeighborhood{}
	}
	view := full
	if spatial != nil {
		view = spatial.neighborhood(full.states, observer)
	}
	if r.visible == nil {
		return view
	}
	private := &actorNeighborhood{states: make([]ActorState, 0, len(view.states))}
	for _, actor := range view.states {
		if actor.ID == observer.ID || r.visible(observer, actor) {
			private.states = append(private.states, actor)
		}
	}
	return private
}
