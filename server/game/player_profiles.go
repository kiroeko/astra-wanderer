package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

const showcaseSize = 8

var errRenameItem = &httpapi.HTTPError{Status: http.StatusConflict, Code: "rename_item_missing",
	Message: "the account does not have a name change item"}
var errBirthdaySet = &httpapi.HTTPError{Status: http.StatusConflict, Code: "birthday_already_set",
	Message: "the player birthday has already been set"}

type ProfileRules struct {
	DefaultAvatar     string              `json:"default_avatar"`
	DefaultBackground string              `json:"default_background"`
	RenameItem        string              `json:"rename_item"`
	Cosmetics         map[string][]string `json:"cosmetics"`
}

func defaultProfileRules() ProfileRules {
	return ProfileRules{DefaultAvatar: "default-avatar", DefaultBackground: "default-background", RenameItem: "rename-card",
		Cosmetics: map[string][]string{"avatar": {"default-avatar"}, "background": {"default-background"}}}
}

func (rules ProfileRules) clone() ProfileRules {
	rules.Cosmetics = maps.Clone(rules.Cosmetics)
	for kind, items := range rules.Cosmetics {
		rules.Cosmetics[kind] = slices.Clone(items)
	}
	return rules
}

func (start PlayerStart) WithProfiles(config *ProfileRules) (PlayerStart, error) {
	rules := defaultProfileRules()
	if config != nil {
		rules = config.clone()
	}
	if !keys.Valid(rules.RenameItem, 64) ||
		!slices.Contains(rules.Cosmetics["avatar"], rules.DefaultAvatar) ||
		!slices.Contains(rules.Cosmetics["background"], rules.DefaultBackground) {
		return PlayerStart{}, fmt.Errorf("invalid profile defaults or rename item")
	}
	for kind, items := range rules.Cosmetics {
		switch kind {
		case "avatar", "background", "frame", "title":
		default:
			return PlayerStart{}, fmt.Errorf("unknown profile cosmetic category %q", kind)
		}
		for i, item := range items {
			if !keys.Valid(item, 64) || slices.Contains(items[:i], item) {
				return PlayerStart{}, fmt.Errorf("invalid or repeated %s %q", kind, item)
			}
		}
	}
	start.profiles = rules
	return start, nil
}

type PlayerBirthday struct {
	Month int `json:"month"`
	Day   int `json:"day"`
}

func (b PlayerBirthday) valid() bool {
	date := time.Date(2000, time.Month(b.Month), b.Day, 0, 0, 0, 0, time.UTC)
	return b.Month >= 1 && b.Month <= 12 && b.Day >= 1 && b.Day <= 31 && int(date.Month()) == b.Month && date.Day() == b.Day
}

type PlayerAppearance struct {
	Avatar     string          `json:"avatar"`
	Background string          `json:"background"`
	Frame      string          `json:"frame,omitempty"`
	Title      string          `json:"title,omitempty"`
	Signature  string          `json:"signature"`
	Birthday   *PlayerBirthday `json:"birthday,omitempty"`
}

type PlayerProfileCard struct {
	PlayerID    string   `json:"player_id"`
	DisplayName string   `json:"display_name"`
	Showcase    []string `json:"showcase"`
	PlayerAppearance
}

type playerProfileView struct {
	PlayerProfileCard
	Unlocked map[string][]string `json:"unlocked"`
}

func (rules ProfileRules) initialize(ctx context.Context, tx *sql.Tx, account string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO player_profiles (account_id,avatar,background) VALUES ($1,$2,$3)`,
		account, rules.DefaultAvatar, rules.DefaultBackground); err != nil {
		return err
	}
	if err := rules.grant(ctx, tx, account, "avatar", rules.DefaultAvatar); err != nil {
		return err
	}
	return rules.grant(ctx, tx, account, "background", rules.DefaultBackground)
}

func (rules ProfileRules) grant(ctx context.Context, tx *sql.Tx, account, kind, item string) error {
	if !slices.Contains(rules.Cosmetics[kind], item) {
		return postgres.ErrInvalid
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO player_profile_unlocks (account_id,kind,item_key)
		VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, account, kind, item)
	return err
}

func readPlayerCard(ctx context.Context, db worldStateReader, account string) (PlayerProfileCard, error) {
	card := PlayerProfileCard{PlayerID: account}
	var birthday PlayerBirthday
	var showcase []byte
	err := db.QueryRowContext(ctx, `SELECT a.display_name,p.avatar,p.background,p.frame,p.title,p.signature,
		p.birth_month,p.birth_day,
		(SELECT jsonb_agg(COALESCE(s.character_id,'') ORDER BY slots.slot)
		 FROM generate_series(1,$2::integer) AS slots(slot)
		 LEFT JOIN player_showcase s ON s.account_id=p.account_id AND s.slot=slots.slot)
		FROM player_profiles p JOIN accounts a ON a.id=p.account_id
		WHERE p.account_id=$1 AND a.deletion_requested_at IS NULL`, account, showcaseSize).
		Scan(&card.DisplayName, &card.Avatar, &card.Background, &card.Frame, &card.Title, &card.Signature,
			&birthday.Month, &birthday.Day, &showcase)
	if postgres.IsMissing(err) {
		err = postgres.ErrNotFound
	}
	if err != nil {
		return PlayerProfileCard{}, err
	}
	if birthday.Month != 0 {
		card.Birthday = &birthday
	}
	return card, json.Unmarshal(showcase, &card.Showcase)
}

func readProfileUnlocks(ctx context.Context, tx *sql.Tx, account string) (map[string][]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT kind,item_key FROM player_profile_unlocks WHERE account_id=$1 ORDER BY kind,item_key`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	unlocked := make(map[string][]string)
	for rows.Next() {
		var kind, item string
		if err := rows.Scan(&kind, &item); err != nil {
			return nil, err
		}
		unlocked[kind] = append(unlocked[kind], item)
	}
	return unlocked, rows.Err()
}

type profileChange struct {
	Avatar     *string         `json:"avatar"`
	Background *string         `json:"background"`
	Frame      *string         `json:"frame"`
	Title      *string         `json:"title"`
	Signature  *string         `json:"signature"`
	Birthday   *PlayerBirthday `json:"birthday"`
	Showcase   *[]string       `json:"showcase"`
}

func validPlayerSignature(value string) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= 160 && !strings.ContainsRune(value, 0)
}

func updateProfileAppearance(ctx context.Context, tx *sql.Tx, account string, appearance PlayerAppearance) error {
	var birthday PlayerBirthday
	if appearance.Birthday != nil {
		birthday = *appearance.Birthday
	}
	_, err := tx.ExecContext(ctx, `UPDATE player_profiles SET avatar=$2,background=$3,frame=$4,title=$5,signature=$6,birth_month=$7,birth_day=$8
		WHERE account_id=$1`, account, appearance.Avatar, appearance.Background, appearance.Frame, appearance.Title, appearance.Signature,
		birthday.Month, birthday.Day)
	return err
}

func writeShowcase(ctx context.Context, tx *sql.Tx, account string, showcase []string) error {
	if len(showcase) > showcaseSize {
		return postgres.ErrInvalid
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM player_showcase WHERE account_id=$1", account); err != nil {
		return err
	}
	for i, member := range showcase {
		if member == "" {
			continue
		}
		if !keys.Valid(member, 64) {
			return postgres.ErrInvalid
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO player_showcase (account_id,slot,character_id)
			SELECT $1::varchar,$2::smallint,id FROM characters WHERE id=$3 AND account_id=$1::varchar`, account, i+1, member)
		if err := postgres.ChangedRevision(result, err); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) updateProfile(ctx context.Context, user identity.Identity, change profileChange) (playerProfileView, error) {
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (playerProfileView, error) {
		if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
			return playerProfileView{}, err
		}
		if err := identity.LockGameSession(ctx, tx, user); err != nil {
			return playerProfileView{}, err
		}
		card, err := readPlayerCard(ctx, tx, user.ID)
		if err != nil {
			return playerProfileView{}, err
		}
		unlocked, err := readProfileUnlocks(ctx, tx, user.ID)
		if err != nil {
			return playerProfileView{}, err
		}
		for _, part := range []struct {
			kind     string
			edit     *string
			dest     *string
			optional bool
		}{
			{"avatar", change.Avatar, &card.Avatar, false},
			{"background", change.Background, &card.Background, false},
			{"frame", change.Frame, &card.Frame, true},
			{"title", change.Title, &card.Title, true},
		} {
			if part.edit == nil {
				continue
			}
			item := *part.edit
			if !(part.optional && item == "") && (!slices.Contains(unlocked[part.kind], item) ||
				!slices.Contains(s.profiles.Cosmetics[part.kind], item)) {
				return playerProfileView{}, postgres.ErrInvalid
			}
			*part.dest = item
		}
		if change.Signature != nil {
			if !validPlayerSignature(*change.Signature) {
				return playerProfileView{}, postgres.ErrInvalid
			}
			card.Signature = *change.Signature
		}
		if change.Birthday != nil {
			if !change.Birthday.valid() {
				return playerProfileView{}, postgres.ErrInvalid
			}
			if card.Birthday != nil && *card.Birthday != *change.Birthday {
				return playerProfileView{}, errBirthdaySet
			}
			card.Birthday = change.Birthday
		}
		if change.Showcase != nil {
			if err := writeShowcase(ctx, tx, user.ID, *change.Showcase); err != nil {
				return playerProfileView{}, err
			}
			card.Showcase = make([]string, showcaseSize)
			copy(card.Showcase, *change.Showcase)
		}
		if err := updateProfileAppearance(ctx, tx, user.ID, card.PlayerAppearance); err != nil {
			return playerProfileView{}, err
		}
		return playerProfileView{PlayerProfileCard: card, Unlocked: unlocked}, nil
	})
}

func (s *Service) registerProfiles(routes PlayerRoutes) {
	routes.Protect("GET /v1/player-profiles/{player}", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		account := r.PathValue("player")
		if !keys.Valid(account, 64) {
			return postgres.ErrInvalid
		}
		card, err := readPlayerCard(r.Context(), s.Store.DB(), account)
		return httpjson.OK(w, card, err)
	})
	routes.Protect("GET /v1/player-profiles/{player}/showcase/{character}", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		detail, err := s.showcasedCharacter(r.Context(), r.PathValue("player"), r.PathValue("character"))
		return httpjson.OK(w, detail, err)
	})
	routes.Protect("GET /v1/player-save/profile", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		ctx := r.Context()
		tx, err := s.Store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return err
		}
		defer tx.Rollback()
		card, err := readPlayerCard(ctx, tx, user.ID)
		if err != nil {
			return err
		}
		unlocked, err := readProfileUnlocks(ctx, tx, user.ID)
		return httpjson.OK(w, playerProfileView{PlayerProfileCard: card, Unlocked: unlocked}, err)
	})
	routes.Protect("PATCH /v1/player-save/profile", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input profileChange
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		card, err := s.updateProfile(r.Context(), user, input)
		return httpjson.OK(w, card, err)
	})
}

// RenamePlayerTx runs under the account and current access-session locks taken
// by the platform's authenticated profile update.
func (s *Service) RenamePlayerTx(ctx context.Context, tx *sql.Tx, account identity.Account, revision, name, request string) (identity.Account, error) {
	if !keys.Valid(request, 96) {
		return identity.Account{}, postgres.ErrInvalid
	}
	var same bool
	err := tx.QueryRowContext(ctx, `SELECT requested_name=$3 AND requested_revision=$4,requested_name,result_revision
		FROM player_profile_renames WHERE account_id=$1 AND request_id=$2`, account.ID, request, name, revision).
		Scan(&same, &account.DisplayName, &account.ProfileRevision)
	if !postgres.IsMissing(err) {
		if err == nil && !same {
			return identity.Account{}, postgres.ErrConflict
		}
		return account, err
	}
	if account.ProfileRevision != revision {
		return identity.Account{}, postgres.ErrConflict
	}
	if account.DisplayName != name {
		writer, err := lockPlayerBackpack(ctx, tx, account.ID)
		if err != nil {
			return identity.Account{}, err
		}
		spent, err := writer.Spend(ctx, assets.GoldCurrency, "player-rename", request, nil, assets.ItemStack{Key: s.profiles.RenameItem, Quantity: 1})
		if err != nil {
			return identity.Account{}, err
		}
		if !spent {
			return identity.Account{}, errRenameItem
		}
		account.ProfileRevision, err = identity.SetDisplayNameTx(ctx, tx, account.ID, name)
		if err != nil {
			return identity.Account{}, err
		}
		account.DisplayName = name
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO player_profile_renames (account_id,request_id,requested_name,requested_revision,result_revision)
		VALUES ($1,$2,$3,$4,$5)`, account.ID, request, name, revision, account.ProfileRevision)
	return account, err
}

func (s *Service) showcasedCharacter(ctx context.Context, account, id string) (characterDetails, error) {
	if !keys.Valid(account, 64) || !keys.Valid(id, 64) {
		return characterDetails{}, postgres.ErrInvalid
	}
	tx, err := s.Store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return characterDetails{}, err
	}
	defer tx.Rollback()
	card, err := readPlayerCard(ctx, tx, account)
	if err != nil {
		return characterDetails{}, err
	}
	if !slices.Contains(card.Showcase, id) {
		return characterDetails{}, postgres.ErrNotFound
	}
	character, err := characters.ReadOwned(ctx, tx, account, id)
	if err != nil {
		return characterDetails{}, err
	}
	formation, err := readFormation(ctx, tx, account, "")
	if err != nil && !postgres.IsMissing(err) {
		return characterDetails{}, err
	}
	saved, err := readGrowthEquipment(ctx, tx, character, false, formation.EquipmentOverrides[id])
	if err != nil {
		return characterDetails{}, err
	}
	preset, err := s.growth.teamEquipment(saved.Growth, formation.EquipmentOverrides[id])
	if err != nil {
		return characterDetails{}, err
	}
	return s.describeCharacter(ctx, tx, character, saved, preset)
}
