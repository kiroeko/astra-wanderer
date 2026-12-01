package exploration

import (
	"fmt"
	"slices"
)

type FurnitureType struct {
	Item string `json:"item"`
	Name string `json:"name"`
}

type Furnishing struct {
	Capacity int             `json:"capacity"`
	Items    []FurnitureType `json:"items"`
}

const MaxHomeFurniture = 1024

func (m Layout) validateFurnishing() error {
	if m.Furnishing == nil {
		return nil
	}
	furnishing := m.Furnishing
	if !m.Home || furnishing.Capacity < 1 || furnishing.Capacity > MaxHomeFurniture ||
		len(furnishing.Items) == 0 || len(furnishing.Items) > 128 {
		return fmt.Errorf("invalid furnishing configuration in %q", m.Key)
	}
	keys := make(map[string]bool, len(furnishing.Items))
	for _, item := range furnishing.Items {
		if !validKey(item.Item) || !validLabel(item.Name) || keys[item.Item] {
			return fmt.Errorf("invalid furniture item %q in %q", item.Item, m.Key)
		}
		keys[item.Item] = true
	}
	return nil
}

func (m Layout) FurnitureName(item string) string {
	if m.Furnishing != nil {
		if index := slices.IndexFunc(m.Furnishing.Items, func(candidate FurnitureType) bool { return candidate.Item == item }); index >= 0 {
			return m.Furnishing.Items[index].Name
		}
	}
	return ""
}
