package backend

import (
	"fmt"
	"maps"
	"slices"
)

const maxMatchStringValues = 16

func ValidateMatchStringProperties(properties map[string][]string) error {
	if len(properties) > maxRoomLabels {
		return fmt.Errorf("matchmaking string properties allow up to %d names: %w", maxRoomLabels, ErrInvalid)
	}
	for key, values := range properties {
		if !validLabelKey(key) || len(values) > maxMatchStringValues {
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

func normalizeMatchStrings(mode Mode, request *MatchRequest) error {
	if len(request.StringProperties) > maxRoomLabels || len(request.StringFilters) > maxRoomLabels ||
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
