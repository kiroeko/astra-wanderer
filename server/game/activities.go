package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

type ActivityRule struct {
	Dungeon     *dungeons.Rule `json:"dungeon,omitempty"`
	Solo        bool           `json:"solo"`
	Multiplayer bool           `json:"multiplayer"`
	Players     int            `json:"players,omitempty"`
}

func (rule ActivityRule) CloneDefinition() ActivityRule {
	rule.Dungeon = rule.Dungeon.Clone()
	return rule
}

type Activity struct {
	Key                string `json:"key"`
	Name               string `json:"name"`
	WorldPartyCapacity int    `json:"world_party_capacity,omitempty"`
	ActivityRule
}

type activityEntry struct {
	Grant *admission.Grant    `json:"grant,omitempty"`
	Match *matchmaking.Status `json:"match,omitempty"`
}

func (s *Service) SetActivities(activities []Activity) {
	s.activities = slices.Clone(activities)
	for i := range s.activities {
		s.activities[i].ActivityRule = s.activities[i].ActivityRule.CloneDefinition()
	}
}

func (s *Service) activity(key string) (Activity, bool) {
	index := slices.IndexFunc(s.activities, func(activity Activity) bool { return activity.Key == key })
	if index < 0 {
		return Activity{}, false
	}
	return s.activities[index], true
}

func (s *Service) IsDungeonMode(key string) bool {
	activity, found := s.activity(key)
	return found && activity.Dungeon != nil
}

func (s *Service) registerActivities(routes PlayerRoutes) {
	routes.Protect("GET /v1/activities", func(w http.ResponseWriter, _ *http.Request, _ identity.Identity) error {
		activities := s.activities
		if activities == nil {
			activities = []Activity{}
		}
		return httpjson.OK(w, activities, nil)
	})
	routes.Protect("POST /v1/activities/{activity}/enter", s.enterActivity)
	routes.Protect("PUT /v1/activities/{activity}/unlock", s.unlockDungeon)
}

func (s *Service) enterActivity(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Play   string            `json:"play"`
		Party  string            `json:"party_id,omitempty"`
		Lineup *DungeonSelection `json:"lineup,omitempty"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	activity, found := s.activity(r.PathValue("activity"))
	if !found {
		return postgres.ErrNotFound
	}
	if input.Lineup != nil && (activity.Dungeon == nil || input.Play != "solo") {
		return postgres.ErrInvalid
	}
	switch input.Play {
	case "solo":
		if !activity.Solo || input.Party != "" || s.OpenActivityRoom == nil {
			return postgres.ErrInvalid
		}
	case "multiplayer":
		if !activity.Multiplayer || s.MatchActivity == nil || input.Party != "" && !keys.Valid(input.Party, 64) {
			return postgres.ErrInvalid
		}
	default:
		return postgres.ErrInvalid
	}
	ctx := r.Context()
	save, err := s.playerSaveView(ctx, user.ID)
	if err != nil {
		return err
	}
	if save.RequiredQuest != nil || save.MainQuest != nil {
		return errQuestActivity
	}
	if activity.Dungeon != nil {
		if input.Party != "" {
			return postgres.ErrInvalid
		}
	}
	if input.Play == "solo" {
		var prepared json.RawMessage
		if activity.Dungeon != nil {
			prepared, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (json.RawMessage, error) {
				if err := formations.LockSessionTx(ctx, tx, user); err != nil {
					return nil, err
				}
				if err := s.requireDungeonQuestProgress(ctx, tx, user.ID); err != nil {
					return nil, err
				}
				return s.captureDungeonFormation(ctx, tx, activity, user.ID, input.Lineup)
			})
			if err != nil {
				return err
			}
		}
		grant, err := s.OpenActivityRoom(ctx, user, save.ProtagonistID, activity.Key, prepared)
		return httpjson.OK(w, activityEntry{Grant: &grant}, err)
	}
	if activity.Dungeon != nil {
		if err := s.checkDungeonMember(ctx, s.Store.DB(), activity, user.ID, time.Now()); err != nil {
			return err
		}
	}
	match, err := s.queueActivity(ctx, user, activity, save.ProtagonistID, input.Party)
	if err == nil && match.Grant != nil && !admission.AllowsSession(match.GrantSession, user.SessionID) {
		return identity.ErrForbidden
	}
	return httpjson.OK(w, activityEntry{Match: &match}, err)
}

func (s *Service) queueActivity(ctx context.Context, user identity.Identity, activity Activity, character, party string) (matchmaking.Status, error) {
	request := matchmaking.Request{Mode: activity.Key, MinPlayers: activity.Players, PartyID: party}
	if party == "" {
		request.CharacterID = character
	}
	return s.MatchActivity(ctx, user, request)
}

func (s *Service) openUnlistedActivity(ctx context.Context, user identity.Identity, character, mode string) (admission.Grant, error) {
	if s.OpenActivityRoom == nil {
		return admission.Grant{}, postgres.ErrNotFound
	}
	return s.OpenActivityRoom(ctx, user, character, mode, nil)
}
