package backend

import (
	"fmt"
	"maps"
	"slices"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

const maxMatchStringValues = 16

func ValidateMatchStringProperties(properties map[string][]string) error {
	if len(properties) > roomdirectory.MaxRoomLabels {
		return fmt.Errorf("matchmaking string properties allow up to %d names: %w", roomdirectory.MaxRoomLabels, ErrInvalid)
	}
	for key, values := range properties {
		if !roomdirectory.ValidLabelKey(key) || len(values) > maxMatchStringValues {
			return fmt.Errorf("invalid matchmaking string property %q: %w", key, ErrInvalid)
		}
		seen := make(map[string]bool, len(values))
		for _, value := range values {
			if seen[value] || !ValidKey(value, 48) {
				return fmt.Errorf("invalid or duplicate value for matchmaking string property %q: %w", key, ErrInvalid)
			}
			seen[value] = true
		}
	}
	return nil
}

func cloneMatchStringProperties(properties map[string][]string) map[string][]string {
	if len(properties) == 0 {
		return nil
	}
	result := make(map[string][]string, len(properties))
	for key, values := range properties {
		result[key] = append([]string{}, values...)
	}
	return result
}

func acceptsMatchString(properties map[string][]string, key, value string) bool {
	values, declared := properties[key]
	return declared && ValidKey(value, 48) && (len(values) == 0 || slices.Contains(values, value))
}

func normalizeMatchStrings(mode Mode, request *matchmaking.Request) error {
	if len(request.StringProperties) > roomdirectory.MaxRoomLabels || len(request.StringFilters) > roomdirectory.MaxRoomLabels ||
		request.RoomID != "" && (len(request.StringProperties) != 0 || len(request.StringFilters) != 0) {
		return ErrInvalid
	}
	for key, value := range request.StringProperties {
		if !acceptsMatchString(mode.StringProperties, key, value) {
			return ErrInvalid
		}
	}
	if len(request.StringFilters) != 0 {
		filters := make(map[string][]string, len(request.StringFilters))
		for key, values := range request.StringFilters {
			if len(values) == 0 || len(values) > maxMatchStringValues {
				return ErrInvalid
			}
			for _, value := range values {
				if !acceptsMatchString(mode.StringProperties, key, value) {
					return ErrInvalid
				}
			}
			ordered := slices.Clone(values)
			slices.Sort(ordered)
			filters[key] = slices.Compact(ordered)
		}
		request.StringFilters = filters
	}
	request.StringProperties = maps.Clone(request.StringProperties)
	return nil
}
