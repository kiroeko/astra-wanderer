package netcode

const renderFractionScale = 1 << 16

// RenderView identifies two authoritative snapshots from the viewer's current
// seat, or a single held snapshot. Fraction uses units of 1/65536.
type RenderView struct {
	FromTick, ToTick Tick
	Fraction         uint32
}

func (v RenderView) valid() bool {
	return v.FromTick == v.ToTick && v.Fraction == 0 ||
		v.FromTick < v.ToTick && v.Fraction > 0 && v.Fraction < renderFractionScale
}

// ViewedActor samples the pose a command could have seen. A world can supply
// its deterministic snapshot visibility policy to filter both endpoints. All
// fields other than position come from the visible lower endpoint. Missing or
// discontinuous upper endpoints hold that lower pose until the next snapshot.
func (c Command) ViewedActor(history History, id ActorID, visible func(viewer, other ActorState) bool) (ActorState, bool) {
	view := RenderView{FromTick: c.ViewTick, ToTick: c.ViewTick}
	if c.View != nil {
		view = *c.View
		if !view.valid() {
			return ActorState{}, false
		}
	}
	from, found := c.actorAt(history, view.FromTick, id, visible)
	if !found || view.FromTick == view.ToTick {
		return from, found
	}
	to, found := c.actorAt(history, view.ToTick, id, visible)
	if found && to.Space == from.Space && to.MotionRevision == from.MotionRevision {
		from.X = interpolatePosition(from.X, to.X, view.Fraction)
		from.Z = interpolatePosition(from.Z, to.Z, view.Fraction)
	}
	return from, true
}

func (c Command) actorAt(history History, tick Tick, id ActorID, visible func(viewer, other ActorState) bool) (ActorState, bool) {
	actor, sampled, found := history.ActorAt(tick, id)
	if !found || sampled != tick {
		return ActorState{}, false
	}
	if visible != nil && id != c.Actor {
		viewer, sampled, found := history.ActorAt(tick, c.Actor)
		if !found || sampled != tick || !visible(viewer, actor) {
			return ActorState{}, false
		}
	}
	return actor, true
}

func interpolatePosition(from, to int32, fraction uint32) int32 {
	weight := int64(fraction)
	numerator := int64(from)*(renderFractionScale-weight) + int64(to)*weight
	if numerator < 0 {
		return int32((numerator - renderFractionScale/2) / renderFractionScale)
	}
	return int32((numerator + renderFractionScale/2) / renderFractionScale)
}
