//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func TestExpeditionProjectileGrantsUseServerTemplate(t *testing.T) {
	c, err := Load(Settings{}, "", RoomSettings(netcode.DefaultRoomConfig()), nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.layouts) == 0 {
		t.Fatal("default catalog has no expedition maps")
	}
	for _, mode := range c.Definitions() {
		if c.layouts[mode.Key] == nil || !mode.PersonalWorld {
			continue
		}
		t.Run(mode.Key, func(t *testing.T) {
			for _, tc := range []struct {
				key  string
				save string
				want bool
			}{
				{"vanguard", `{"projectile_actions":[9],"template":"farshot"}`, false},
				{"unknown", `{"projectile_actions":[9],"template":"farshot"}`, false},
				{"farshot", `{"projectile_actions":[],"template":"vanguard"}`, true},
			} {
				character := backend.Character{Profile: characters.Profile{Template: tc.key, Save: backend.CharacterSave{Data: json.RawMessage(tc.save)}}}
				check := func(data []byte, err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
					var profile combat.PlayerProfile
					if err := json.Unmarshal(data, &profile); err != nil {
						t.Fatal(err)
					}
					if charged := slices.Contains(profile.ProjectileActions, exploration.ChargedArrowAction); charged != tc.want {
						t.Errorf("template %q projectile grants = %v, want charged arrow granted: %t", tc.key, profile.ProjectileActions, tc.want)
					}
				}
				check(mode.AdmissionData(character))
				check(mode.PersonalAdmission(character, &backend.PersonalPosition{X: 150, Z: 50}))
			}
		})
	}
}
