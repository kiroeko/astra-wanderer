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
	)
	owners := map[string]string{
		"friendships":                    relationships,
		"friend_requests":                relationships,
		"account_blocks":                 relationships,
		"platform_subscriptions":         subscriptions,
		"platform_subscription_payments": subscriptions,
		"platform_purchases":             commerce,
		"platform_purchase_reversals":    commerce,
		"platform_unfulfilled_reversals": commerce,
		"platform_refund_requests":       commerce,
		"platform_commerce_scopes":       commerce,
		"item_stacks":                    assets,
		"asset_backpacks":                assets,
		"asset_inventory_settings":       assets,
		"asset_equipment":                assets,
		"asset_mail":                     assets,
		"asset_mail_lines":               assets,
		"asset_deliveries":               assets,
		"wallets":                        assets,
		"asset_ledger":                   assets,
		"asset_ledger_wallet_deltas":     assets,
		"asset_ledger_annotations":       assets,
		"operator_grants":                assets,
		"multi_update_receipts":          updates,
		"characters":                     characters,
		"deleted_characters":             characters,
		"room_hosts":                     roomDirectory,
		"hosted_rooms":                   roomDirectory,
		"hosted_room_checkpoints":        roomDirectory,
		"room_result_retirements":        roomDirectory,
		"room_ordered_result_receipts":   roomDirectory,
		"room_listings":                  roomDirectory,
		"room_reward_results":            roomResults,
		"room_reward_receipts":           roomResults,
		"reward_outbox":                  roomResults,
		"match_tickets":                  matchmaking,
		"match_ticket_members":           matchmaking,
		"match_queue_positions":          matchmaking,
		"world_states":                   worlds,
		"home_furniture":                 "game/",
		"home_furniture_actions":         "game/",
		"room_access_changes":            accessChanges,
		"realtime_stream_messages":       streams,
		"realtime_streams":               streams,
		"realtime_stream_accounts":       streams,
		"realtime_stream_members":        streams,
		"scoreboards":                    scoreboards,
		"scoreboard_entries":             scoreboards,
		"scoreboard_participants":        scoreboards,
		"scoreboard_requests":            scoreboards,
		"scoreboard_reset_listeners":     scoreboards,
		"leaderboard_scores":             seasons,
		"tournaments":                    tournaments,
		"tournament_entries":             tournaments,
		"storage_objects":                storage,
		"storage_index_scopes":           storage,
		"storage_index_definitions":      storage,
		"storage_index_values":           storage,
		"account_save_slots":             storage,
		"chat_messages":                  chat,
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
