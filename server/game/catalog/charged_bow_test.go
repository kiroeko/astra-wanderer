//go:build amd64 && (windows || (linux && cgo))

package catalog

import (
	"encoding/json"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestExpeditionChargedBowUsesServerTemplate(t *testing.T) {
	c, err := Load(Settings{}, "", RoomSettings(netcode.DefaultRoomConfig()), nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Layouts) == 0 {
		t.Fatal("default catalog has no expedition maps")
	}
	for _, mode := range c.Definitions() {
		if c.Layouts[mode.Key] == nil {
			continue
		}
		t.Run(mode.Key, func(t *testing.T) {
			for _, tc := range []struct {
				key  string
				save string
				want bool
			}{
				{"vanguard", `{"charged_bow":true,"template":"farshot"}`, false},
				{"unknown", `{"charged_bow":true,"template":"farshot"}`, false},
				{"farshot", `{"charged_bow":false,"template":"vanguard"}`, true},
			} {
				character := backend.Character{Template: tc.key, Save: backend.CharacterSave{Data: json.RawMessage(tc.save)}}
				check := func(data []byte, err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
					var profile combat.PlayerProfile
					if err := json.Unmarshal(data, &profile); err != nil {
						t.Fatal(err)
					}
					if profile.ChargedBow != tc.want {
						t.Errorf("template %q charged bow = %t, want %t", tc.key, profile.ChargedBow, tc.want)
					}
				}
				check(mode.AdmissionData(character))
				check(mode.PersonalAdmission(character, &backend.PersonalPosition{X: 150, Z: 50}))
			}
		})
	}
}
