package netcode

import "math"

const renderFractionScale = 1 << 16

// RenderView identifies two authoritative snapshots from the viewer's current
// seat, or a single held snapshot. Fraction uses units of 1/65536.
type RenderView struct {
	FromTick, ToTick      Tick
	Fraction              uint32
	ExtrapolationFraction uint32 `json:",omitempty"`
}

func (v RenderView) valid() bool {
	if v.ExtrapolationFraction > 0 {
		return v.FromTick < v.ToTick && v.Fraction == 0 && v.ExtrapolationFraction <= 30*renderFractionScale
	}
	return v.FromTick == v.ToTick && v.Fraction == 0 ||
		v.FromTick < v.ToTick && v.Fraction > 0 && v.Fraction < renderFractionScale
}

// ViewedActor samples the pose a command could have seen. A world can supply
// its deterministic snapshot visibility policy to filter both endpoints. All
// fields other than position come from the visible lower endpoint. Missing or
// discontinuous upper endpoints hold that lower pose until the next snapshot.
func (c Command) ViewedActor(history History, id ActorID, visible func(viewer, other ActorState) bool) (ActorState, bool) {
	view := c.originalView()
	if !view.valid() {
		return ActorState{}, false
	}
	from, found := c.actorAt(history, view.FromTick, id, visible)
	if view.ExtrapolationFraction > 0 {
		to, present := c.actorAt(history, view.ToTick, id, visible)
		if present && found && from.continuousWith(to) {
			to.X = extrapolatePosition(from.X, to.X, view)
			to.Y = extrapolatePosition(from.Y, to.Y, view)
			to.Z = extrapolatePosition(from.Z, to.Z, view)
		}
		return to, present
	}
	if !found || view.FromTick == view.ToTick {
		return from, found
	}
	to, found := c.actorAt(history, view.ToTick, id, visible)
	if found && from.continuousWith(to) {
		from.X = interpolatePosition(from.X, to.X, view.Fraction)
		from.Y = interpolatePosition(from.Y, to.Y, view.Fraction)
		from.Z = interpolatePosition(from.Z, to.Z, view.Fraction)
	}
	return from, true
}

func (c Command) originalView() RenderView {
	if c.View != nil {
		return *c.View
	}
	return RenderView{FromTick: c.ViewTick, ToTick: c.ViewTick}
}

func (a ActorState) continuousWith(other ActorState) bool {
	if a.Space != other.Space || a.MotionRevision != other.MotionRevision {
		return false
	}
	if a.Origin == other.Origin {
		return true
	}
	return a.Origin != nil && other.Origin != nil && *a.Origin == *other.Origin
}

func extrapolatePosition(from, to int32, view RenderView) int32 {
	span := min(view.ToTick-view.FromTick, Tick(math.MaxInt64/renderFractionScale))
	denominator := int64(span) * renderFractionScale
	delta := (int64(to) - int64(from)) * int64(view.ExtrapolationFraction)
	offset := delta / denominator
	if remainder := delta % denominator; remainder >= (denominator+1)/2 {
		offset++
	} else if remainder <= -(denominator+1)/2 {
		offset--
	}
	return int32(max(int64(math.MinInt32), min(int64(math.MaxInt32), int64(to)+offset)))
}

func (c Command) actorAt(history History, tick Tick, id ActorID, visible func(viewer, other ActorState) bool) (ActorState, bool) {
	actorAt := history.ActorAt
	if retained, supported := history.(*historyBuffer); c.Buffered && supported {
		actorAt = retained.actorAtBuffered
	}
	actor, sampled, found := actorAt(tick, id)
	if !found || sampled != tick {
		return ActorState{}, false
	}
	if visible != nil && id != c.Actor {
		viewer, sampled, found := actorAt(tick, c.Actor)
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
