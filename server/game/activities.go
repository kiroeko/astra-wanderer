package game

import (
	"context"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

type ActivityRule struct {
	Solo        bool `json:"solo"`
	Multiplayer bool `json:"multiplayer"`
	Players     int  `json:"players,omitempty"`
}

type Activity struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	ActivityRule
}

type activityEntry struct {
	Grant *admission.Grant    `json:"grant,omitempty"`
	Match *matchmaking.Status `json:"match,omitempty"`
}

func (s *Service) SetActivities(activities []Activity) {
	s.activities = slices.Clone(activities)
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
}

func (s *Service) enterActivity(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Play  string `json:"play"`
		Party string `json:"party_id,omitempty"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	index := slices.IndexFunc(s.activities, func(activity Activity) bool { return activity.Key == r.PathValue("activity") })
	if index < 0 {
		return postgres.ErrNotFound
	}
	activity := s.activities[index]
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
	if input.Play == "solo" {
		grant, err := s.OpenActivityRoom(ctx, user, save.ProtagonistID, activity.Key)
		return httpjson.OK(w, activityEntry{Grant: &grant}, err)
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
