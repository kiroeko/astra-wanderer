package game

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/home"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func (s *Service) useAffinityDevice(ctx context.Context, tx *sql.Tx, character characters.Profile, member RoomObservation, key, receipt string) (roles.AffinityView, error) {
	layout := s.layouts[member.Mode]
	if layout == nil || !member.Personal || !layout.Home || member.WorldID == "" {
		return roles.AffinityView{}, postgres.ErrNotFound
	}
	device, found := layout.AffinityDevice(key)
	if !found {
		return roles.AffinityView{}, postgres.ErrNotFound
	}
	position := spatial.Point{X: member.Actor.X, Y: member.Actor.Y, Z: member.Actor.Z}
	if !member.HasActor || !position.Near(device.Position, device.Radius) {
		return roles.AffinityView{}, exploration.ErrInteractionOutOfRange
	}
	template, _ := s.templates.Lookup(character.Template)
	current, err := s.growth.Affinity.View(ctx, tx, template, character.ID)
	if err != nil || current.Level == roles.MaxAffinityLevel {
		return current, err
	}
	if err := home.UseAffinityDeviceTx(ctx, tx, character.AccountID, member.WorldID, member.Mode, key, device.CooldownSeconds); err != nil {
		return roles.AffinityView{}, err
	}
	if err := s.applyAffinityExperience(ctx, tx, character.AccountID, character.ID, character.Template,
		growthReceipt("home/"+receipt, 0), device.Experience); err != nil {
		return roles.AffinityView{}, err
	}
	return s.growth.Affinity.View(ctx, tx, template, character.ID)
}
