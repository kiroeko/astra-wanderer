package game

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

type farmHarvestRules struct {
	// The configuration schema also accepts integral numbers written as 2.0.
	TurnipQuantity float64 `json:"turnip_quantity"`
}

type expeditionMapSummary struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

func (s *Service) Operations(farmEnabled bool) []backend.Operation {
	operations := make([]backend.Operation, 0, 2)
	if farmEnabled {
		operations = append(operations, backend.NewOperation(backend.OperationDefinition{
			ID: "farm.harvest-reward", Summary: "读取账号当前的农场采收奖励规则",
			InputSchema: json.RawMessage(backend.EmptyOperationSchema), OperatorPermission: "configs.read", TargetAccount: true,
		}, func(ctx context.Context, caller backend.OperationCaller, _ backend.EmptyOperationInput) (farmHarvestRules, error) {
			release, err := s.Store.Configs.Read(ctx, caller.SubjectAccountID, farmHarvestConfig)
			if err != nil {
				return farmHarvestRules{}, err
			}
			var rules farmHarvestRules
			err = json.Unmarshal(release.Value, &rules)
			if err == nil && s.metrics.harvestRules != nil {
				s.metrics.harvestRules.Add(1)
			}
			return rules, err
		}))
	}
	if len(s.Layouts) != 0 {
		operations = append(operations, backend.NewOperation(backend.OperationDefinition{
			ID: "expedition.maps", Summary: "列出当前探索玩法的开放地图",
			InputSchema: json.RawMessage(backend.EmptyOperationSchema),
		}, func(_ context.Context, _ backend.OperationCaller, _ backend.EmptyOperationInput) ([]expeditionMapSummary, error) {
			mapsAvailable := make([]expeditionMapSummary, 0, len(s.Layouts))
			for _, key := range slices.Sorted(maps.Keys(s.Layouts)) {
				layout := s.Layouts[key]
				if layout.Parent == "" {
					mapsAvailable = append(mapsAvailable, expeditionMapSummary{Key: key, Name: layout.Name})
				}
			}
			if s.metrics.expeditionMaps != nil {
				s.metrics.expeditionMaps.Add(1)
			}
			return mapsAvailable, nil
		}))
	}
	return operations
}
