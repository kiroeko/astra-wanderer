package game

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
)

type FarmHarvestRules struct {
	// The configuration schema also accepts integral numbers written as 2.0.
	TurnipQuantity float64 `json:"turnip_quantity"`
}

type ExpeditionMapSummary struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

func (s *Service) ReadFarmHarvestRules(ctx context.Context, account string) (FarmHarvestRules, error) {
	release, err := s.Configs.Read(ctx, account, farmHarvestConfig)
	if err != nil {
		return FarmHarvestRules{}, err
	}
	var rules FarmHarvestRules
	err = json.Unmarshal(release.Value, &rules)
	return rules, err
}

func (s *Service) ExpeditionMaps() []ExpeditionMapSummary {
	open := make([]ExpeditionMapSummary, 0, len(s.layouts))
	for _, key := range slices.Sorted(maps.Keys(s.layouts)) {
		layout := s.layouts[key]
		if layout.Parent == "" {
			open = append(open, ExpeditionMapSummary{Key: key, Name: layout.Name})
		}
	}
	return open
}
