package spatial

import "fmt"

// Reach is a horizontal radius and separate allowances above and below a point.
// Bounds supplies the box for broad-phase queries. Includes and Touches refine it.
type Reach struct {
	Horizontal int32 `json:"horizontal"`
	Below      int32 `json:"below"`
	Above      int32 `json:"above"`
}

func (r Reach) Bounds(origin Point) Box {
	return Box{
		Min: origin.Sub(Point{r.Horizontal, r.Below, r.Horizontal}),
		Max: origin.Add(Point{r.Horizontal, r.Above, r.Horizontal}),
	}
}

func (r Reach) Includes(origin, point Point) bool {
	dx, dy, dz := int64(point.X)-int64(origin.X), int64(point.Y)-int64(origin.Y), int64(point.Z)-int64(origin.Z)
	radius := int64(r.Horizontal)
	return dy >= -int64(r.Below) && dy <= int64(r.Above) && dx >= -radius && dx <= radius &&
		dz >= -radius && dz <= radius && dx*dx+dz*dz <= radius*radius
}

func (r Reach) Touches(origin Point, box Box) bool {
	return r.Includes(origin, Point{
		max(box.Min.X, min(origin.X, box.Max.X)),
		max(box.Min.Y, min(origin.Y, box.Max.Y)),
		max(box.Min.Z, min(origin.Z, box.Max.Z)),
	})
}

func (r Reach) valid() bool {
	return r.Horizontal >= 0 && r.Horizontal <= CoordinateLimit && r.Below >= 0 && r.Below <= CoordinateLimit &&
		r.Above >= 0 && r.Above <= CoordinateLimit
}

func (r Reach) covers(other Reach) bool {
	return r.Horizontal >= other.Horizontal && r.Below >= other.Below && r.Above >= other.Above
}

type TerrainPolicy struct {
	OverviewScene string `json:"overview_scene"`
	Detail        Reach  `json:"detail"`
	Proxy         Reach  `json:"proxy"`
	LookaheadMS   uint32 `json:"lookahead_ms"`
	RetainMS      uint32 `json:"retain_ms"`
	FogStart      int32  `json:"fog_start"`
	FogEnd        int32  `json:"fog_end"`
}

func (p TerrainPolicy) valid() bool {
	return validSceneName(p.OverviewScene) && p.Detail.valid() && p.Detail.Horizontal > 0 && p.Proxy.valid() &&
		p.Proxy.covers(p.Detail) && p.LookaheadMS <= 5_000 && p.RetainMS <= 60_000 &&
		p.FogStart >= 0 && p.FogEnd > p.FogStart && p.FogEnd <= 2*CoordinateLimit
}

type ResidencyPolicy struct {
	Active        Reach  `json:"active"`
	Warm          Reach  `json:"warm"`
	LeadLimit     Reach  `json:"lead_limit"`
	LookaheadMS   uint32 `json:"lookahead_ms"`
	ActiveGraceMS uint32 `json:"active_grace_ms"`
	WarmGraceMS   uint32 `json:"warm_grace_ms"`
}

func (p ResidencyPolicy) valid(body Cylinder) bool {
	return p.Active.valid() && p.Active.Horizontal >= body.Radius && p.Warm.valid() && p.Warm.covers(p.Active) &&
		p.LeadLimit.valid() && p.LookaheadMS <= 5_000 && p.ActiveGraceMS <= 60_000 && p.WarmGraceMS <= 60_000
}

type AreaDescription struct {
	ID     string `json:"id"`
	Bounds Box    `json:"bounds"`
}

// An enclosed area is a separate replication space in the same room.
type Area struct {
	AreaDescription
	Residency *ResidencyPolicy `json:"residency,omitempty"`
}

// PrefetchLink prepares named destinations when a present player enters the
// trigger. Links are directional and only grant warm residency.
type PrefetchLink struct {
	ID       string   `json:"id"`
	Trigger  Box      `json:"trigger"`
	FromArea string   `json:"from_area,omitempty"`
	Chunks   []string `json:"chunks"`
}

// SpaceAt uses half-open area bounds so a shared face has a single owner.
// Space zero is the exterior. IDs 1 and above follow the immutable area order.
func (d Definition) SpaceAt(p Point) uint32 {
	for i, area := range d.Areas {
		if area.Bounds.ContainsHalfOpen(p) {
			return uint32(i + 1)
		}
	}
	return 0
}

func (d Definition) validateAreas() (map[string]uint32, error) {
	if len(d.Areas) > 1_024 {
		return nil, fmt.Errorf("too many enclosed spatial areas")
	}
	spaces := map[string]uint32{"": 0}
	for i, area := range d.Areas {
		if !validSceneName(area.ID) || spaces[area.ID] != 0 || !area.Bounds.Valid() || !d.Bounds.ContainsBox(area.Bounds) ||
			area.Residency != nil && !area.Residency.valid(d.Body) {
			return nil, fmt.Errorf("invalid spatial area %q", area.ID)
		}
		for _, previous := range d.Areas[:i] {
			a, b := area.Bounds, previous.Bounds
			if a.Min.X < b.Max.X && b.Min.X < a.Max.X && a.Min.Y < b.Max.Y && b.Min.Y < a.Max.Y &&
				a.Min.Z < b.Max.Z && b.Min.Z < a.Max.Z {
				return nil, fmt.Errorf("spatial areas %q and %q overlap", area.ID, previous.ID)
			}
		}
		spaces[area.ID] = uint32(i + 1)
	}
	return spaces, nil
}

func (d Definition) validateLinks(spaces map[string]uint32, chunks map[string]bool) error {
	if len(d.Links) > 4_096 {
		return fmt.Errorf("too many spatial prefetch links")
	}
	ids := make(map[string]bool, len(d.Links))
	for _, link := range d.Links {
		space, known := spaces[link.FromArea]
		if !validSceneName(link.ID) || ids[link.ID] || !known || !link.Trigger.Valid() || !d.Bounds.ContainsBox(link.Trigger) ||
			space != 0 && !d.Areas[space-1].Bounds.ContainsBox(link.Trigger) || len(link.Chunks) == 0 || len(link.Chunks) > 64 {
			return fmt.Errorf("invalid spatial prefetch link %q", link.ID)
		}
		ids[link.ID] = true
		targets := make(map[string]bool, len(link.Chunks))
		for _, name := range link.Chunks {
			if !chunks[name] || targets[name] {
				return fmt.Errorf("invalid or repeated chunk %q for spatial link %q", name, link.ID)
			}
			targets[name] = true
		}
	}
	return nil
}
