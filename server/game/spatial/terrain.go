package spatial

import "fmt"

// TerrainDefinition supplies Godot's scene catalog and loading rules.
type TerrainDefinition struct {
	TerrainPolicy
	Chunks        []SceneChunk      `json:"chunks"`
	Areas         []AreaDescription `json:"areas,omitempty"`
	PrefetchLinks []RegionLink      `json:"prefetch_links,omitempty"`
}

type SceneChunk struct {
	ID         string `json:"id"`
	Bounds     Box    `json:"bounds"`
	Area       string `json:"area,omitempty"`
	ProxyScene string `json:"proxy_scene,omitempty"`
}

func (d TerrainDefinition) validate(world Box) error {
	if !d.TerrainPolicy.valid() || len(d.Chunks) < 1 || len(d.Chunks) > 32_768 {
		return fmt.Errorf("invalid terrain streaming policy or chunk count")
	}
	areas, err := validateAreas(world, d.Areas)
	if err != nil {
		return err
	}
	chunks := make(map[string]bool, len(d.Chunks))
	scenes := map[string]bool{d.OverviewScene: true}
	for _, chunk := range d.Chunks {
		if _, known := areas[chunk.Area]; !known || !validSceneName(chunk.ID) || scenes[chunk.ID] ||
			!chunk.Bounds.Valid() || !world.ContainsBox(chunk.Bounds) {
			return fmt.Errorf("invalid terrain chunk %q", chunk.ID)
		}
		scenes[chunk.ID] = true
		chunks[chunk.ID] = true
		if proxy := chunk.ProxyScene; proxy != "" {
			if !validSceneName(proxy) || scenes[proxy] {
				return fmt.Errorf("invalid or repeated proxy scene %q for terrain chunk %q", proxy, chunk.ID)
			}
			scenes[proxy] = true
		}
	}
	return validateLinks(d.PrefetchLinks, areas, chunks)
}
