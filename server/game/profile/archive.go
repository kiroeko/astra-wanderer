package profile

import (
	"context"
	"database/sql"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type Snapshot struct {
	Appearance
	Showcase []string            `json:"showcase"`
	Unlocked map[string][]string `json:"unlocked"`
}

func (profile Snapshot) Valid(roster []string) bool {
	if len(profile.Showcase) != ShowcaseSize || !validPlayerSignature(profile.Signature) ||
		profile.Birthday != nil && !profile.Birthday.valid() {
		return false
	}
	for _, character := range profile.Showcase {
		if character != "" && !slices.Contains(roster, character) {
			return false
		}
	}
	if !slices.Contains(profile.Unlocked["avatar"], profile.Avatar) ||
		!slices.Contains(profile.Unlocked["background"], profile.Background) ||
		profile.Frame != "" && !slices.Contains(profile.Unlocked["frame"], profile.Frame) ||
		profile.Title != "" && !slices.Contains(profile.Unlocked["title"], profile.Title) {
		return false
	}
	for kind, items := range profile.Unlocked {
		switch kind {
		case "avatar", "background", "frame", "title":
		default:
			return false
		}
		for i, item := range items {
			if !keys.Valid(item, 64) || slices.Contains(items[:i], item) {
				return false
			}
		}
	}
	return true
}

func ExportTx(ctx context.Context, tx *sql.Tx, account string) (Snapshot, error) {
	card, err := ReadCard(ctx, tx, account)
	if err != nil {
		return Snapshot{}, err
	}
	unlocked, err := readProfileUnlocks(ctx, tx, account)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Appearance: card.Appearance, Showcase: card.Showcase, Unlocked: unlocked}, nil
}

func ImportTx(ctx context.Context, tx *sql.Tx, account string,
	profile Snapshot, mapping map[string]string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO player_profiles (account_id,avatar,background)
		VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, account, profile.Avatar, profile.Background); err != nil {
		return err
	}
	if err := updateProfileAppearance(ctx, tx, account, profile.Appearance); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM player_profile_unlocks WHERE account_id=$1", account); err != nil {
		return err
	}
	for kind, items := range profile.Unlocked {
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_profile_unlocks (account_id,kind,item_key)
			SELECT $1,$2,item FROM unnest($3::varchar[]) item`, account, kind, items); err != nil {
			return err
		}
	}
	showcase := make([]string, len(profile.Showcase))
	for i, character := range profile.Showcase {
		showcase[i] = mapping[character]
	}
	return writeShowcase(ctx, tx, account, showcase)
}
