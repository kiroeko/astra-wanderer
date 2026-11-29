package backend

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	chatapp "github.com/kiroeko/astra-wanderer/server/platform/application/chat"
	chathttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
)

func TestPostgresStandaloneChatWithoutRoomAuthority(t *testing.T) {
	fixture := testPostgresStore(t)
	ctx, db := t.Context(), fixture.DB()
	player := roomTestSession(t, ctx, fixture, Player, "game")
	admin := roomTestSession(t, ctx, fixture, Admin, "operator")
	repository, err := chat.New(db, chat.Effects{})
	if err != nil {
		t.Fatal(err)
	}
	moderation, err := chatapp.NewModeration(db)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	players, operators := standalonePolicies(t, db, mux)
	if err := chathttp.RegisterPlayer(players, repository, chathttp.ChannelAccess{}, chathttp.PlayerOperations{}); err != nil {
		t.Fatal(err)
	}
	if err := chathttp.RegisterOperator(operators, moderation); err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(mux)
	defer host.Close()
	roomTestRequest(t, ctx, host, "GET", "/v1/chat/room/arena", player.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/chat/guild/arena", player.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/admin/chat", player.AccessToken, "", 403, nil)
	const world = "/v1/chat/world/global"
	requestKey := rand.Text()
	post := `{"body":"hello from an independently mounted chat"}`
	var message, retry chat.Message
	roomTestRequest(t, ctx, host, "POST", world, player.AccessToken, post, 200, &message, requestKey)
	roomTestRequest(t, ctx, host, "POST", world, player.AccessToken, post, 200, &retry, requestKey)
	if message.ID == 0 || retry.ID != message.ID {
		t.Fatalf("unexpected persistent receipt: %+v / %+v", message, retry)
	}
	var page chatapp.OperatorPage
	roomTestRequest(t, ctx, host, "GET", "/v1/admin/chat?scope=world&channel=global&sender_id="+player.ID, admin.AccessToken, "", 200, &page)
	if len(page.Messages) != 1 || page.Messages[0].ID != strconv.FormatUint(message.ID, 10) {
		t.Fatalf("unexpected moderated history: %+v", page)
	}
	var receipt chatapp.RemovalReceipt
	remove := `{"scope":"world","channel":"global","ids":["` + strconv.FormatUint(message.ID, 10) + `"],"reason":"standalone moderation"}`
	roomTestRequest(t, ctx, host, "POST", "/v1/admin/chat/removals", admin.AccessToken, remove, 200, &receipt, rand.Text())
	if receipt.Removed != 1 {
		t.Fatalf("expected one removed message, got %+v", receipt)
	}
}
