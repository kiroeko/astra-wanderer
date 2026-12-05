package core_test

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var tableMutation = regexp.MustCompile(`(?i)\b(?:INSERT\s+INTO|UPDATE|DELETE\s+FROM)\s+(?:public\.)?([a-z_][a-z_0-9]*)\b`)

func TestDomainWriteOwnership(t *testing.T) {
	const (
		relationships = "platform/services/community/relationships/"
		subscriptions = "platform/services/economy/subscriptions/"
		commerce      = "platform/services/economy/commerce/"
		assets        = "platform/services/economy/assets/"
		updates       = "platform/services/economy/updates/"
		characters    = "platform/services/identity/characters/"
		roomDirectory = "platform/services/rooms/directory/"
		roomAdmission = "platform/services/rooms/admission/"
		roomResults   = "platform/services/rooms/results/"
		matchmaking   = "platform/services/rooms/matchmaking/"
		worlds        = "platform/services/worlds/"
		accessChanges = "platform/services/rooms/accesschanges/"
		streams       = "platform/services/realtime/streams/"
		scoreboards   = "platform/services/competition/scoreboards/"
		seasons       = "platform/services/competition/seasons/"
		tournaments   = "platform/services/competition/tournaments/"
		storage       = "platform/services/storage/"
		chat          = "platform/services/community/chat/"
		scene         = "game/scene/"
		combat        = "game/combat/"
		dungeons      = "game/dungeons/"
		exploration   = "game/exploration/"
		formations    = "game/formations/"
		home          = "game/home/"
		objectives    = "game/objectives/"
		profile       = "game/profile/"
		quests        = "game/quests/"
		roles         = "game/roles/"
		shop          = "game/shop/"
		stamina       = "game/stamina/"
	)
	owners := map[string]string{
		"friendships":                       relationships,
		"friend_requests":                   relationships,
		"account_blocks":                    relationships,
		"platform_subscriptions":            subscriptions,
		"platform_subscription_payments":    subscriptions,
		"platform_purchases":                commerce,
		"platform_purchase_reversals":       commerce,
		"platform_unfulfilled_reversals":    commerce,
		"platform_refund_requests":          commerce,
		"platform_commerce_scopes":          commerce,
		"item_stacks":                       assets,
		"asset_backpacks":                   assets,
		"asset_inventory_settings":          assets,
		"asset_equipment":                   assets,
		"asset_mail":                        assets,
		"asset_mail_lines":                  assets,
		"asset_deliveries":                  assets,
		"wallets":                           assets,
		"asset_ledger":                      assets,
		"asset_ledger_wallet_deltas":        assets,
		"asset_ledger_annotations":          assets,
		"operator_grants":                   assets,
		"multi_update_receipts":             updates,
		"characters":                        characters,
		"room_hosts":                        roomDirectory,
		"hosted_rooms":                      roomDirectory,
		"hosted_room_checkpoints":           roomDirectory,
		"room_result_retirements":           roomDirectory,
		"room_ordered_result_receipts":      roomDirectory,
		"room_listings":                     roomDirectory,
		"room_reward_results":               roomResults,
		"room_reward_receipts":              roomResults,
		"room_passages":                     roomAdmission,
		"reward_outbox":                     roomResults,
		"match_tickets":                     matchmaking,
		"match_ticket_members":              matchmaking,
		"match_queue_positions":             matchmaking,
		"world_states":                      worlds,
		"room_access_changes":               accessChanges,
		"realtime_stream_messages":          streams,
		"realtime_streams":                  streams,
		"realtime_stream_accounts":          streams,
		"realtime_stream_members":           streams,
		"scoreboards":                       scoreboards,
		"scoreboard_entries":                scoreboards,
		"scoreboard_participants":           scoreboards,
		"scoreboard_requests":               scoreboards,
		"scoreboard_reset_listeners":        scoreboards,
		"leaderboard_scores":                seasons,
		"tournaments":                       tournaments,
		"tournament_entries":                tournaments,
		"storage_objects":                   storage,
		"storage_index_scopes":              storage,
		"storage_index_definitions":         storage,
		"storage_index_values":              storage,
		"account_save_slots":                storage,
		"chat_messages":                     chat,
		"player_main_worlds":                scene,
		"player_world_safe_points":          scene,
		"player_world_visit_moves":          scene,
		"player_revival_passages":           scene,
		"player_revival_visits":             scene,
		"dungeon_entry_worlds":              scene,
		"dungeon_returns":                   scene,
		"player_character_vitals":           combat,
		"dungeon_completions":               dungeons,
		"dungeon_reward_claims":             dungeons,
		"dungeon_reward_usage":              dungeons,
		"dungeon_unlocks":                   dungeons,
		"dungeon_parties":                   dungeons,
		"dungeon_entry_reservations":        dungeons,
		"dungeon_party_members":             dungeons,
		"exploration_drops":                 exploration,
		"exploration_collection_states":     exploration,
		"exploration_collection_receipts":   exploration,
		"exploration_guard_refreshes":       exploration,
		"exploration_guard_activations":     exploration,
		"exploration_encounter_completions": exploration,
		"exploration_encounter_awards":      exploration,
		"exploration_encounter_declines":    exploration,
		"expedition_object_states":          exploration,
		"expedition_object_actions":         exploration,
		"world_boss_rewards":                exploration,
		"world_boss_reward_claims":          exploration,
		"player_formations":                 formations,
		"player_home_worlds":                home,
		"player_affinity_device_use":        home,
		"home_furniture":                    home,
		"home_furniture_actions":            home,
		"player_objective_progress":         objectives,
		"player_stat_counts":                objectives,
		"player_stat_events":                objectives,
		"player_profiles":                   profile,
		"player_profile_unlocks":            profile,
		"player_showcase":                   profile,
		"player_profile_renames":            profile,
		"player_quests":                     quests,
		"player_quest_room_projections":     quests,
		"player_formation_room_projections": formations,
		"player_quest_defeats":              quests,
		"player_quest_participation":        quests,
		"player_quest_item_deliveries":      quests,
		"player_main_quest_runs":            quests,
		"player_character_affinity":         roles,
		"player_affinity_grants":            roles,
		"player_shop_exchanges":             shop,
		"player_stamina":                    stamina,
		"player_stamina_restorations":       stamina,
	}
	server := filepath.Join("..", "..")
	for _, directory := range []string{"platform/core", "platform/services", "platform/application", "platform/httpapi", "platform/backend", "game", "cmd"} {
		platformDirectory, inPlatform := strings.CutPrefix(directory, "platform/")
		root := filepath.Join("..", platformDirectory)
		if !inPlatform {
			root = filepath.Join(server, directory)
			// A standalone platform checkout has no application packages to scan.
			if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		files := token.NewFileSet()
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(path) != ".go" ||
				strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".pb.go") {
				return err
			}
			file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			local := directory + "/" + filepath.ToSlash(relative)
			ast.Inspect(file, func(node ast.Node) bool {
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				statement, _ := strconv.Unquote(literal.Value)
				for _, mutation := range tableMutation.FindAllStringSubmatch(statement, -1) {
					table := strings.ToLower(mutation[1])
					if owner, owned := owners[table]; owned && !strings.HasPrefix(local, owner) {
						t.Errorf("%s writes %s outside its owner %s", files.Position(literal.Pos()), table, owner)
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
