package game

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/profile"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func (start PlayerStart) WithProfiles(config *profile.Rules) (PlayerStart, error) {
	rules, err := profile.Resolve(config, start.inventory)
	if err != nil {
		return PlayerStart{}, err
	}
	start.profiles = rules
	return start, nil
}

func (s *Service) RegisterProfileOperators(register httpapi.Operator) {
	profile.RegisterOperators(register, s.Store.DB(), s.profiles)
}

func (s *Service) RenamePlayerTx(ctx context.Context, tx *sql.Tx, account identity.Account, revision, name, request string) (identity.Account, error) {
	return s.profiles.RenameTx(ctx, tx, account, revision, name, request)
}

func (s *Service) UnlockProfileCosmeticTx(ctx context.Context, tx *sql.Tx, account, kind, item string) error {
	return s.profiles.UnlockTx(ctx, tx, account, kind, item)
}

func (s *Service) describeShowcasedCharacter(ctx context.Context, tx *sql.Tx, character characters.Profile) (characterDetails, error) {
	saved, err := readGrowthEquipment(ctx, tx, character, false)
	if err != nil {
		return characterDetails{}, err
	}
	return s.describeCharacter(ctx, tx, character, saved)
}
