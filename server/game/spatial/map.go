package spatial

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// Definition is gameplay metadata. Scene resources and their terrain
// colliders are packaged with the client under the matching scene set.
type Definition struct {
	Scenes    string          `json:"scenes"`
	Bounds    Box             `json:"bounds"`
	Camp      Point           `json:"camp"`
	Body      Cylinder        `json:"body"`
	Network   Reach           `json:"network_interest"`
	Residency ResidencyPolicy `json:"residency"`
	Terrain   TerrainPolicy   `json:"terrain"`
	Areas     []Area          `json:"areas,omitempty"`
	Links     []PrefetchLink  `json:"prefetch_links,omitempty"`
	Chunks    []Chunk         `json:"chunks"`
	Vaults    []Vault         `json:"vaults,omitempty"`
	Attacks   []Attack        `json:"attacks"`
}

type Chunk struct {
	ChunkDescription
	Guards []Guard `json:"guards,omitempty"`
}

type ChunkDescription struct {
	ID         string `json:"id"`
	Bounds     Box    `json:"bounds"`
	Area       string `json:"area,omitempty"`
	ProxyScene string `json:"proxy_scene,omitempty"`
}

type Guard struct {
	Position Point `json:"position"`
	Health   int32 `json:"health"`
}

// A key grants access to one protected volume for the current seat.
type Vault struct {
	Volume Box   `json:"volume"`
	Key    Point `json:"key"`
	Chest  Point `json:"chest"`
}

type Attack struct {
	Kind       uint32 `json:"kind"`
	Name       string `json:"name"`
	Damage     int32  `json:"damage"`
	CooldownMS uint32 `json:"cooldown_ms"`
	Boxes      []Box  `json:"boxes"` // Local axes, positive Z is forward.
}

const InspectVaultAction uint32 = 2

type View struct {
	Scenes        string   `json:"scenes"`
	Bounds        Box      `json:"bounds"`
	Camp          Point    `json:"camp"`
	Body          Cylinder `json:"body"`
	PrimaryAttack uint32   `json:"primary_attack"`
	Vaults        []Vault  `json:"vaults,omitempty"`
}

func (d Definition) View() View {
	return View{Scenes: d.Scenes, Bounds: d.Bounds, Camp: d.Camp, Body: d.Body,
		PrimaryAttack: d.Attacks[0].Kind, Vaults: slices.Clone(d.Vaults)}
}

func (d Definition) Revision() string {
	encoded, _ := json.Marshal(d)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (d Definition) GuardCount() int {
	count := 0
	for _, chunk := range d.Chunks {
		count += len(chunk.Guards)
	}
	return count
}

func (d Definition) Validate() error {
	if !validSceneName(d.Scenes) || !d.Bounds.Valid() ||
		d.Body.Radius < 100 || d.Body.Radius > 4_000 || d.Body.Height < 2*d.Body.Radius || d.Body.Height > 8_000 ||
		!d.ValidPosition(d.Camp) ||
		!d.Network.valid() || d.Network.Horizontal == 0 || !d.Residency.valid(d.Body) || !d.Terrain.valid() ||
		len(d.Chunks) < 1 || len(d.Chunks) > 32_768 || d.GuardCount() > 32_768 ||
		len(d.Vaults) > 32 || len(d.Attacks) == 0 || len(d.Attacks) > 32 {
		return fmt.Errorf("invalid spatial map bounds, body, interest or content counts")
	}
	areas, err := d.validateAreas()
	if err != nil {
		return err
	}
	chunks := make(map[string]bool, len(d.Chunks))
	scenes := map[string]bool{d.Terrain.OverviewScene: true}
	for _, chunk := range d.Chunks {
		space, known := areas[chunk.Area]
		if !validSceneName(chunk.ID) || scenes[chunk.ID] || !known || !chunk.Bounds.Valid() || !d.Bounds.ContainsBox(chunk.Bounds) {
			return fmt.Errorf("invalid spatial chunk %q", chunk.ID)
		}
		scenes[chunk.ID] = true
		chunks[chunk.ID] = true
		if proxy := chunk.ProxyScene; proxy != "" {
			if !validSceneName(proxy) || scenes[proxy] {
				return fmt.Errorf("invalid or repeated proxy scene %q for spatial chunk %q", proxy, chunk.ID)
			}
			scenes[proxy] = true
		}
		for _, guard := range chunk.Guards {
			if !chunk.Bounds.Contains(guard.Position) || !d.ValidPosition(guard.Position) || d.SpaceAt(guard.Position) != space ||
				guard.Health < 1 || guard.Health > 1_000_000 {
				return fmt.Errorf("invalid guard in spatial chunk %q", chunk.ID)
			}
		}
	}
	if err := d.validateLinks(areas, chunks); err != nil {
		return err
	}
	for i, vault := range d.Vaults {
		if !vault.Volume.Valid() || !d.Bounds.ContainsBox(vault.Volume) ||
			!d.Bounds.Contains(vault.Key) || vault.Volume.Intersects(d.Body.Bounds(vault.Key)) ||
			vault.Volume.Intersects(d.Body.Bounds(d.Camp)) || !vault.Volume.Contains(vault.Chest) {
			return fmt.Errorf("invalid protected volume, key or chest for vault %d", i)
		}
	}
	attacks := map[uint32]bool{InspectVaultAction: true}
	for _, attack := range d.Attacks {
		if attack.Kind == 0 || attacks[attack.Kind] || !keys.Valid(attack.Name, 64) ||
			attack.Damage < 1 || attack.Damage > 1_000_000 || attack.CooldownMS < 50 || attack.CooldownMS > 60_000 ||
			len(attack.Boxes) == 0 || len(attack.Boxes) > 8 {
			return fmt.Errorf("invalid spatial attack %q", attack.Name)
		}
		attacks[attack.Kind] = true
		for _, box := range attack.Boxes {
			if !box.Valid() || box.Min.X < -32_000 || box.Min.Y < -32_000 || box.Min.Z < -32_000 ||
				box.Max.X > 32_000 || box.Max.Y > 32_000 || box.Max.Z > 32_000 {
				return fmt.Errorf("invalid hitbox for spatial attack %q", attack.Name)
			}
		}
	}
	return nil
}

func validSceneName(name string) bool {
	return keys.Valid(name, 64) && name == strings.ToLower(name) && !strings.ContainsRune(name, '.')
}

func (d Definition) ValidPosition(feet Point) bool {
	return d.Bounds.Contains(feet) && d.Bounds.ContainsBox(d.Body.Bounds(feet))
}

func (a Attack) WorldBox(box Box, feet Point, direction byte) Box {
	rotate := func(p Point) Point {
		switch direction {
		case 1:
			return Point{p.Z, p.Y, -p.X}
		case 2:
			return Point{-p.X, p.Y, -p.Z}
		case 3:
			return Point{-p.Z, p.Y, p.X}
		default:
			return p
		}
	}
	return Between(feet.Add(rotate(box.Min)), feet.Add(rotate(box.Max)))
}
