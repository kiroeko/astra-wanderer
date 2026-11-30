//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"context"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func gameplayOperations(service *game.Service, farmEnabled bool, metrics *backend.ApplicationMetrics) ([]backend.Operation, error) {
	harvest, err := metrics.RegisterCounter("operation_reads",
		backend.ApplicationMetricLabel{Key: "mode", Value: "farm"},
		backend.ApplicationMetricLabel{Key: "operation", Value: "harvest_rules"})
	if err != nil {
		return nil, err
	}
	maps, err := metrics.RegisterCounter("operation_reads",
		backend.ApplicationMetricLabel{Key: "mode", Value: "expedition"},
		backend.ApplicationMetricLabel{Key: "operation", Value: "map_list"})
	if err != nil {
		return nil, err
	}
	operations := make([]backend.Operation, 0, 2)
	if farmEnabled {
		operations = append(operations, backend.NewOperation(backend.OperationDefinition{
			ID: "farm.harvest-reward", Summary: "读取账号当前的农场采收奖励规则",
			InputSchema: json.RawMessage(backend.EmptyOperationSchema), OperatorPermission: "configs.read", TargetAccount: true,
		}, func(ctx context.Context, caller backend.OperationCaller, _ backend.EmptyOperationInput) (game.FarmHarvestRules, error) {
			rules, err := service.ReadFarmHarvestRules(ctx, caller.SubjectAccountID)
			if err == nil {
				harvest.Add(1)
			}
			return rules, err
		}))
	}
	if len(service.ExpeditionMaps()) != 0 {
		operations = append(operations, backend.NewOperation(backend.OperationDefinition{
			ID: "expedition.maps", Summary: "列出当前探索玩法的开放地图",
			InputSchema: json.RawMessage(backend.EmptyOperationSchema),
		}, func(_ context.Context, _ backend.OperationCaller, _ backend.EmptyOperationInput) ([]game.ExpeditionMapSummary, error) {
			maps.Add(1)
			return service.ExpeditionMaps(), nil
		}))
	}
	return operations, nil
}
