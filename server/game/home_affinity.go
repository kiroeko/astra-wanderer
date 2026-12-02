package game

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

var errAffinityDeviceCooldown = &httpapi.HTTPError{Status: http.StatusConflict, Code: "affinity_device_cooldown",
	Message: "this affinity device is cooling down"}

func (s *Service) useAffinityDevice(ctx context.Context, tx *sql.Tx, character characters.Profile, member RoomObservation, key, receipt string) (affinityView, error) {
	layout := s.layouts[member.Mode]
	if layout == nil || !member.Personal || !layout.Home || member.WorldID == "" {
		return affinityView{}, postgres.ErrNotFound
	}
	device, found := layout.AffinityDevice(key)
	if !found {
		return affinityView{}, postgres.ErrNotFound
	}
	position := spatial.Point{X: member.Actor.X, Y: member.Actor.Y, Z: member.Actor.Z}
	if !member.HasActor || !position.Near(device.Position, device.Radius) {
		return affinityView{}, errInteractionOutOfRange
	}
	template, _ := s.templates.lookup(character.Template)
	current, err := s.affinityView(ctx, tx, template, character.ID)
	if err != nil || current.Level == maxAffinityLevel {
		return current, err
	}
	if device.CooldownSeconds > 0 {
		claimed, err := tx.ExecContext(ctx, `INSERT INTO player_affinity_device_use (account_id,world_id,map_key,device_key,next_at)
			VALUES ($1,$2,$3,$4,clock_timestamp()+$5::double precision*interval '1 second')
			ON CONFLICT(account_id,world_id,map_key,device_key) DO UPDATE SET next_at=EXCLUDED.next_at
			WHERE player_affinity_device_use.next_at<=clock_timestamp()`, character.AccountID, member.WorldID, member.Mode, key, device.CooldownSeconds)
		if err != nil {
			return affinityView{}, err
		}
		if count, err := claimed.RowsAffected(); err != nil || count == 0 {
			if err != nil {
				return affinityView{}, err
			}
			return affinityView{}, errAffinityDeviceCooldown
		}
	}
	if err := s.applyAffinityExperience(ctx, tx, character.AccountID, character.ID, character.Template,
		growthReceipt("home/"+receipt, 0), device.Experience); err != nil {
		return affinityView{}, err
	}
	return s.affinityView(ctx, tx, template, character.ID)
}
