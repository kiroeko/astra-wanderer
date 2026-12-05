package exploration

import (
	"encoding/binary"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// GuardDefeatEvent exposes the impact position to observers. Only the host
// uses the finishing seat, contributing actors, rosters and locked world level.
func GuardDefeatEvent(event netcode.WorldEvent, point Point, finisher netcode.ActorID, participants []netcode.ActorID, level uint32) netcode.WorldEvent {
	return GuardDefeatAt(event, netcode.SpatialPosition{X: point.X, Z: point.Z}, 0, finisher, participants, level)
}

type guardDefeatServerData struct {
	Finisher         netcode.ActorID              `json:"finisher"`
	Participants     []netcode.ActorID            `json:"participants"`
	WorldLevel       uint32                       `json:"level"`
	Height           int32                        `json:"height"`
	Space            uint32                       `json:"space"`
	Rosters          map[netcode.ActorID][]string `json:"rosters,omitempty"`
	DetachedFinisher string                       `json:"detached_finisher,omitempty"`
}

// A projectile can outlive the original seat. Preserve its stable combat
// credit without treating that player as a member of the defeat-time roster.
func AttachDetachedFinisher(event *netcode.WorldEvent, principal string) {
	if !keys.Valid(principal, 64) {
		return
	}
	defeat, valid := decodeGuardDefeat(*event)
	if valid {
		defeat.DetachedFinisher = principal
		event.ServerData, _ = json.Marshal(defeat.guardDefeatServerData)
	}
}

func GuardDefeatAt(event netcode.WorldEvent, point netcode.SpatialPosition, space uint32, finisher netcode.ActorID, participants []netcode.ActorID, level uint32) netcode.WorldEvent {
	event.Payload = binary.LittleEndian.AppendUint32(nil, uint32(point.X))
	event.Payload = binary.LittleEndian.AppendUint32(event.Payload, uint32(point.Z))
	event.ServerData, _ = json.Marshal(guardDefeatServerData{Finisher: finisher, Participants: participants, WorldLevel: level, Height: point.Y, Space: space})
	return event
}

// CaptureGuardRosters binds the deployed owned characters at the kill tick.
// A present but empty roster represents a party made entirely of trial roles.
func CaptureGuardRosters(event *netcode.WorldEvent, roster func(netcode.ActorID) ([]string, bool)) {
	defeat, valid := decodeGuardDefeat(*event)
	if !valid || len(defeat.Participants) == 0 {
		return
	}
	for _, participant := range defeat.Participants {
		if characters, found := roster(participant); found {
			if defeat.Rosters == nil {
				defeat.Rosters = make(map[netcode.ActorID][]string)
			}
			defeat.Rosters[participant] = characters
		}
	}
	if len(defeat.Rosters) != 0 {
		event.ServerData, _ = json.Marshal(defeat.guardDefeatServerData)
	}
}

type guardDefeatInfo struct {
	position netcode.SpatialPosition
	guardDefeatServerData
}

func decodeGuardDefeat(event netcode.WorldEvent) (guardDefeatInfo, bool) {
	var info guardDefeatInfo
	if len(event.Payload) != 8 || len(event.ServerData) > 16*1024 ||
		json.Unmarshal(event.ServerData, &info.guardDefeatServerData) != nil ||
		!ValidWorldLevel(info.WorldLevel) || len(info.Participants) > netcode.MaxRoomPlayers ||
		info.DetachedFinisher != "" && !keys.Valid(info.DetachedFinisher, 64) {
		return guardDefeatInfo{}, false
	}
	for seat, roster := range info.Rosters {
		if seat == 0 || !slices.Contains(info.Participants, seat) || len(roster) > combat.FormationSize {
			return guardDefeatInfo{}, false
		}
		for i, id := range roster {
			if !keys.Valid(id, 64) || slices.Contains(roster[:i], id) {
				return guardDefeatInfo{}, false
			}
		}
	}
	info.position = netcode.SpatialPosition{X: int32(binary.LittleEndian.Uint32(event.Payload)), Z: int32(binary.LittleEndian.Uint32(event.Payload[4:])),
		Y: info.Height}
	return info, true
}
