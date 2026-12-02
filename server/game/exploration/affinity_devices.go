package exploration

import (
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
)

type AffinityDevice struct {
	Key             string        `json:"key"`
	Name            string        `json:"name"`
	Position        spatial.Point `json:"position"`
	Radius          int32         `json:"radius"`
	Experience      int64         `json:"experience"`
	CooldownSeconds uint32        `json:"cooldown_seconds,omitempty"`
}

func (m Layout) validateAffinityDevices() error {
	if len(m.AffinityDevices) > 64 || len(m.AffinityDevices) != 0 && !m.Home {
		return fmt.Errorf("affinity devices require a home map")
	}
	seen := make(map[string]bool, len(m.AffinityDevices))
	for _, device := range m.AffinityDevices {
		if !validKey(device.Key) || !validLabel(device.Name) || seen[device.Key] ||
			device.Radius < 1 || device.Radius > 20_000 || device.Experience < 1 || device.Experience > 1_000_000_000_000 ||
			!m.ValidDungeonPosition(device.Position) {
			return fmt.Errorf("invalid affinity device %q", device.Key)
		}
		seen[device.Key] = true
	}
	return nil
}

func (m Layout) AffinityDevice(key string) (AffinityDevice, bool) {
	index := slices.IndexFunc(m.AffinityDevices, func(device AffinityDevice) bool { return device.Key == key })
	if index < 0 {
		return AffinityDevice{}, false
	}
	return m.AffinityDevices[index], true
}
