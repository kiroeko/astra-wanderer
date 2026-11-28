package game

import "github.com/kiroeko/astra-wanderer/server/platform/backend"

type operationMetrics struct {
	harvestRules, expeditionMaps *backend.ApplicationCounter
}

// RegisterMetrics registers the game's local measurements before the HTTP API starts.
func (s *Service) RegisterMetrics(registry *backend.ApplicationMetrics) error {
	harvestRules, err := registry.RegisterCounter("operation_reads",
		backend.ApplicationMetricLabel{Key: "mode", Value: "farm"},
		backend.ApplicationMetricLabel{Key: "operation", Value: "harvest_rules"})
	if err != nil {
		return err
	}
	expeditionMaps, err := registry.RegisterCounter("operation_reads",
		backend.ApplicationMetricLabel{Key: "mode", Value: "expedition"},
		backend.ApplicationMetricLabel{Key: "operation", Value: "map_list"})
	if err != nil {
		return err
	}
	s.metrics = operationMetrics{harvestRules, expeditionMaps}
	return nil
}
