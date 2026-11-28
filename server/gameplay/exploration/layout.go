// Package exploration defines the authored data used by exploration rooms.
package exploration

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/netcode"
)

//go:embed layouts.json
var defaultLayouts []byte

type Point = netcode.SpawnPosition

type Rect struct {
	Min Point `json:"min"`
	Max Point `json:"max"`
}

func (r Rect) Contains(point Point) bool {
	return point.X >= r.Min.X && point.X <= r.Max.X && point.Z >= r.Min.Z && point.Z <= r.Max.Z
}

func (r Rect) valid() bool {
	const limit = 1_000_000
	return r.Min.X >= -limit && r.Max.X <= limit && r.Min.Z >= -limit && r.Max.Z <= limit &&
		r.Min.X < r.Max.X && r.Min.Z < r.Max.Z
}

type Portal struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Position    Point  `json:"position"`
	Arrival     Point  `json:"arrival"`
	Radius      int32  `json:"radius"`
	Destination string `json:"destination"`
}

type Drop struct {
	Item       string `json:"item"`
	Quantity   int64  `json:"quantity"`
	Experience int64  `json:"experience"`
}

type Layout struct {
	Key            string   `json:"key"`
	Name           string   `json:"name"`
	Parent         string   `json:"parent,omitempty"`
	Capacity       int      `json:"capacity"`
	Bounds         Rect     `json:"bounds"`
	Camp           Point    `json:"camp"`
	Blockers       []Rect   `json:"blockers"`
	Guards         []Point  `json:"guards"`
	DetectionRange int32    `json:"detection_range"`
	Portals        []Portal `json:"portals"`
	Drop           *Drop    `json:"drop,omitempty"`
}

type MapView struct {
	Key      string   `json:"key"`
	Name     string   `json:"name"`
	Bounds   Rect     `json:"bounds"`
	Camp     Point    `json:"camp"`
	Indoor   bool     `json:"indoor"`
	Blockers []Rect   `json:"blockers"`
	Portals  []Portal `json:"portals"`
}

func (m *Layout) View() *MapView {
	if m == nil {
		return nil
	}
	return &MapView{Key: m.Key, Name: m.Name, Bounds: m.Bounds, Camp: m.Camp, Indoor: m.Parent != "",
		Blockers: m.Blockers, Portals: m.Portals}
}

func (m Layout) Walkable(point Point) bool {
	if !m.Bounds.Contains(point) {
		return false
	}
	for _, blocker := range m.Blockers {
		if blocker.Contains(point) {
			return false
		}
	}
	return true
}

func (m Layout) Validate() error {
	if !validKey(m.Key) || !validLabel(m.Name) || m.Capacity < 1 || m.Capacity > 8 ||
		!m.Bounds.valid() || len(m.Blockers) > 32 || len(m.Guards) < 1 || len(m.Guards) > 12 ||
		m.DetectionRange < 1 || m.DetectionRange > 32_000 || len(m.Portals) > 8 {
		return fmt.Errorf("invalid exploration layout %q", m.Key)
	}
	for _, rect := range m.Blockers {
		if !rect.valid() || !m.Bounds.Contains(rect.Min) || !m.Bounds.Contains(rect.Max) {
			return fmt.Errorf("invalid blocker in %q", m.Key)
		}
	}
	if !m.Walkable(m.Camp) {
		return fmt.Errorf("camp is blocked in %q", m.Key)
	}
	for _, guard := range m.Guards {
		if !m.Walkable(guard) {
			return fmt.Errorf("guard spawn is blocked in %q", m.Key)
		}
	}
	keys := make(map[string]bool, len(m.Portals))
	for _, p := range m.Portals {
		if !validKey(p.Key) || keys[p.Key] || !validLabel(p.Name) || !validKey(p.Destination) ||
			p.Radius < 1 || p.Radius > 3_000 || !m.Walkable(p.Position) {
			return fmt.Errorf("invalid portal %q in %q", p.Key, m.Key)
		}
		keys[p.Key] = true
	}
	if d := m.Drop; d != nil && (!validKey(d.Item) || d.Quantity < 1 || d.Quantity > 10_000 ||
		d.Experience < 1 || d.Experience > 10_000) {
		return fmt.Errorf("invalid drop in %q", m.Key)
	}
	return nil
}

func Load(path string) ([]Layout, error) {
	data := defaultLayouts
	if path != "" {
		var err error
		data, err = os.ReadFile(path)
		if err != nil {
			return nil, err
		}
	}
	var catalog struct {
		Version int      `json:"format_version"`
		Maps    []Layout `json:"maps"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&catalog); err != nil {
		return nil, err
	}
	if catalog.Version != 1 || len(catalog.Maps) == 0 || decoder.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("invalid exploration catalog version or contents")
	}
	byKey := make(map[string]Layout, len(catalog.Maps))
	for _, m := range catalog.Maps {
		if err := m.Validate(); err != nil {
			return nil, err
		}
		if _, found := byKey[m.Key]; found || m.Key == "arena" {
			return nil, fmt.Errorf("duplicate or reserved map key %q", m.Key)
		}
		byKey[m.Key] = m
	}
	for _, m := range catalog.Maps {
		for _, p := range m.Portals {
			dest, found := byKey[p.Destination]
			if !found || !dest.Walkable(p.Arrival) ||
				!(m.Parent == "" && dest.Parent == m.Key || m.Parent == dest.Key && dest.Parent == "") {
				return nil, fmt.Errorf("invalid destination for portal %q in %q", p.Key, m.Key)
			}
		}
		if m.Parent != "" {
			parent, found := byKey[m.Parent]
			if !found || parent.Parent != "" || len(m.Portals) == 0 ||
				!slices.ContainsFunc(parent.Portals, func(portal Portal) bool { return portal.Destination == m.Key }) {
				return nil, fmt.Errorf("invalid parent or missing return portal in %q", m.Key)
			}
		}
	}
	return catalog.Maps, nil
}

func validKey(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func validLabel(s string) bool {
	return strings.TrimSpace(s) != "" && len([]rune(s)) <= 32 && !strings.ContainsAny(s, "\x00\r\n\t")
}
