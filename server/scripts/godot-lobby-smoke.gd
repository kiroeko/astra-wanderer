extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_SMOKE_ORIGIN")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_SMOKE_USERNAME")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_SMOKE_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    if not await until(func(): return lobby.get_node("%Worlds").visible):
        fail("Account lobby sign-in failed: " + lobby.get_node("%Message").text)
        return

    if not await check_community(lobby):
        return
    if not await check_live_ops(lobby):
        return
    var modes = lobby.get_node("%Modes")
    for i in range(modes.item_count):
        if modes.get_item_text(i).begins_with("林地探索"):
            modes.select(i)
            break
    if not modes.get_item_text(modes.selected).begins_with("林地探索"):
        fail("Expedition was missing from the mode selector.")
        return
    lobby.get_node("%CharacterName").text = "Smoke Reserve"
    lobby.get_node("%CreateCharacter").pressed.emit()
    if not await until(func(): return lobby.get_node("%Characters").item_count == 2):
        fail("The new character was absent from the lobby.")
        return
    lobby.get_node("%Characters").select(0)
    lobby.get_node("%RoomName").text = "Smoke Expedition"
    lobby.get_node("%CreateRoom").pressed.emit()
    if not await until(func(): return lobby.get_node("%RoomCode").text.length() > 0):
        fail("The expedition room was absent from the lobby.")
        return
    lobby.get_node("%Join").pressed.emit()
    var hud = game.get_node("Interface/HUD")
    if not await until(func(): return hud.get_node("%ArenaHud").visible and game.get_node("Fighters").get_child_count() >= 4):
        fail("Godot did not join the UDP room or render a remote fighter.")
        return
    hud.get_node("%OpenCommunity").pressed.emit()
    var scope = lobby.find_child("ChatScope", true, false)
    var history = lobby.find_child("ChatHistory", true, false)
    if not await until(func(): return lobby.visible and scope.selected == 3 and history.text.length() > 0):
        fail("Room chat was unavailable. Panel %s, channel %d, message %s" %
            [lobby.visible, scope.selected, lobby.get_node("%Message").text])
        return
    lobby.find_child("ChatBody", true, false).text = "Room smoke message"
    lobby.find_child("SendChat", true, false).pressed.emit()
    if not await until(func(): return "Room smoke message" in history.text):
        fail("The active room did not render the new chat message.")
        return
    lobby.get_node("%Back").pressed.emit()
    if lobby.visible:
        fail("The online community panel could not return to the game.")
        return
    if not await check_exploration(game, hud):
        return
    if not await check_farm(lobby, hud):
        return
    print("Godot community, expedition and farm scenes passed.")
    quit(0)

func check_farm(lobby, hud):
    hud.get_node("%Leave").pressed.emit()
    if not await until(func(): return lobby.visible and not lobby.get_node("%CreateRoom").disabled):
        fail("Godot failed to leave the expedition before joining the farm.")
        return false
    var modes = lobby.get_node("%Modes")
    for i in range(modes.item_count):
        if modes.get_item_text(i).begins_with("共耕农场"):
            modes.select(i)
            break
    if not modes.get_item_text(modes.selected).begins_with("共耕农场"):
        fail("The farm mode was missing from the lobby.")
        return false
    lobby.get_node("%RoomCode").text = ""
    lobby.get_node("%RoomName").text = "Smoke Farm"
    lobby.get_node("%CreateRoom").pressed.emit()
    if not await until(func(): return lobby.get_node("%RoomCode").text.length() > 0):
        fail("The farm was absent from the room directory.")
        return false
    lobby.get_node("%Join").pressed.emit()
    var plot = hud.get_node("%FarmPlots/Plot1")
    var status = hud.get_node("%FarmStatus")
    if not await until(func(): return hud.get_node("%FarmHud").visible and "播种" in plot.text):
        fail("Godot did not open the UDP farm scene.")
        return false
    plot.pressed.emit()
    if not await until(func(): return "生长中" in plot.text and "地块 1 已播种" in status.text):
        fail("The planted crop and its committed room effect did not reach the Godot scene.")
        return false
    # The test database can run under WSL and its wall clock may be a few
    # seconds ahead of the Windows client. Allow for that clock difference.
    if not await until(func(): return "收获" in plot.text, 480):
        fail("The farm scene did not display the mature crop: " + plot.text)
        return false
    plot.pressed.emit()
    if not await until(func(): return "播种" in plot.text and "已收获萝卜" in status.text and "地块 1 已收获" in status.text):
        fail("Godot did not show the confirmed harvest and empty plot.")
        return false
    return true

func check_exploration(game, hud):
    var interact = hud.get_node("%Interact")
    var progress = hud.get_node("%ExplorationProgress")
    var player = game.get_node("Fighters/Marin")
    var melee = hud.get_node("%Melee")
    var health = hud.get_node("%TargetHealth")
    if not await until(func(): return not melee.disabled):
        fail("The expedition melee button did not become available.")
        return false
    var health_before = health.value
    melee.pressed.emit()
    if player.get("IsWindingUp") != true or health.value != health_before:
        fail("The controlled fighter should start winding up on the press, before the room resolves damage.")
        return false

    if not await until(func():
        melee.pressed.emit()
        return interact.visible and "拾取" in interact.text
    ):
        fail("The defeated guard did not produce a visible pickup interaction.")
        return false
    interact.pressed.emit()
    if not await until(func(): return progress.visible and "经验 100" in progress.text):
        fail("The exploration HUD did not render the saved pickup experience.")
        return false

    if not await walk_to(player, Vector2(492, -97)) or not await until(func(): return interact.visible and "林地石室" in interact.text):
        fail("Walking the scene did not reveal the configured chamber portal.")
        return false
    interact.pressed.emit()
    var status = hud.get_node("%RoomStatusLabel")
    if not await until(func(): return hud.get_node("%ArenaHud").visible and "林地石室" in status.text):
        fail("Godot did not switch its UDP session to the chamber.")
        return false
    if not await walk_to(player, Vector2(-205, 0)) or not await until(func(): return interact.visible and "返回林地" in interact.text):
        fail("The chamber scene did not show its return portal.")
        return false
    interact.pressed.emit()
    if not await until(func(): return hud.get_node("%ArenaHud").visible and "Smoke Expedition" in status.text):
        fail("Godot did not return to the original forest.")
        return false
    return true

func walk_to(player, destination):
    var keys = ["arena_right", "arena_left", "arena_down", "arena_up"]
    var arrived = false
    for attempt in range(240):
        var difference: Vector2 = destination - player.position
        if difference.length() < 34:
            arrived = true
            break
        var wanted = [difference.x > 9, difference.x < -9, difference.y > 9, difference.y < -9]
        for index in keys.size():
            if wanted[index]:
                Input.action_press(keys[index])
            else:
                Input.action_release(keys[index])
        await create_timer(0.025).timeout
    for key in keys:
        Input.action_release(key)
    return arrived

func check_community(lobby):
    lobby.get_node("%CommunityMenu").pressed.emit()
    var tabs = lobby.find_child("CommunityTabs", true, false)
    var requests = tabs.find_child("FriendRequests", true, false)
    var friends = tabs.find_child("Friends", true, false)
    if not await until(func(): return requests.item_count > 0 and "godot-peer" in requests.get_item_text(0)):
        fail("The friend request did not appear in the player panel.")
        return false
    tabs.find_child("AcceptFriend", true, false).pressed.emit()
    if not await until(func(): return friends.item_count > 0 and "godot-peer" in friends.get_item_text(0)):
        fail("The accepted player did not appear among friends.")
        return false

    tabs.current_tab = 2
    var notices = tabs.find_child("UnreadNotices", true, false)
    if not await until(func(): return notices.item_count >= 4):
        fail("The player panel was missing durable unread notifications.")
        return false
    var announcement = -1
    for i in notices.item_count:
        if "玩家公告验收" in notices.get_item_text(i):
            announcement = i
            break
    if announcement == -1:
        fail("The player panel did not show the delivered announcement title.")
        return false
    notices.select(announcement)
    notices.item_selected.emit(announcement)
    var body = tabs.find_child("NoticeBody", true, false)
    if not body.visible or body.bbcode_enabled or body.text != "服务维护公告\n[测试] 正文按纯文本显示。":
        fail("The player panel did not show the announcement body as plain text.")
        return false
    var count = notices.item_count
    tabs.find_child("ReadNotice", true, false).pressed.emit()
    if not await until(func(): return notices.item_count == count - 1):
        fail("Marking a notice as read did not update the player panel.")
        return false

    tabs.current_tab = 3
    var wallet = tabs.find_child("WalletBalances", true, false)
    var offers = tabs.find_child("TradeOffers", true, false)
    if not await until(func():
        return has_smoke_wallet(wallet, "12 金币") and offers.item_count > 0 and "smoke-pearl" in offers.get_item_text(0)
    ):
        fail("The backpack or incoming trade offer was missing.")
        return false
    tabs.find_child("AcceptTrade", true, false).pressed.emit()
    if not await until(func(): return has_smoke_wallet(wallet, "5 金币") and "已成交" in offers.get_item_text(0)):
        fail("The player's trade did not settle in the Godot UI.")
        return false
    tabs.find_child("OfferTrade", true, false).pressed.emit()
    if not await until(func(): return offers.item_count == 2):
        fail("Godot could not issue a trade offer to a friend's character.")
        return false
    offers.select(0)
    tabs.find_child("CancelTrade", true, false).pressed.emit()
    if not await until(func(): return "已撤回" in offers.get_item_text(0)):
        fail("Godot could not withdraw the outgoing offer.")
        return false

    tabs.current_tab = 4
    var ranks = tabs.find_child("Leaderboard", true, false)
    if not await until(func(): return ranks.item_count > 0 and "胜" in ranks.get_item_text(0)):
        fail("The battle result did not appear on the leaderboard.")
        return false
    lobby.find_child("CommunityBack", true, false).pressed.emit()
    return true

func has_smoke_wallet(wallet, gold_label):
    return wallet.item_count == 2 and wallet.get_item_text(0) == gold_label and wallet.get_item_text(1) == "smoke-token · 4"

func check_live_ops(lobby):
    lobby.get_node("%CommunityMenu").pressed.emit()
    var tabs = lobby.find_child("CommunityTabs", true, false)
    if not await until(func(): return tabs.visible and not lobby.get_node("%CommunityMenu").disabled):
        fail("The player panel was unavailable for the guild and tournament check.")
        return false
    tabs.current_tab = 5
    var create = tabs.find_child("CreateGuild", true, false)
    if not await until(func(): return create.visible and not create.disabled):
        fail("The guild panel was unavailable.")
        return false
    tabs.find_child("GuildName", true, false).text = "Smoke Guild"
    create.pressed.emit()
    var roster = tabs.find_child("GuildRoster", true, false)
    if not await until(func(): return "Smoke Guild" in roster.text and "会长" in roster.text):
        fail("The guild roster did not show its founding member.")
        return false
    tabs.current_tab = 6
    var enter = tabs.find_child("EnterTournament", true, false)
    var choices = tabs.find_child("TournamentChoices", true, false)
    if not await until(func(): return enter.visible and not enter.disabled and choices.item_count > 0 and "Smoke Tournament" in choices.get_item_text(0)):
        fail("The tournament panel did not show the operator's event.")
        return false
    enter.pressed.emit()
    var board = tabs.find_child("TournamentLeaderboard", true, false)
    if not await until(func(): return board.item_count > 0 and "Smoke Character" in board.get_item_text(0)):
        fail("Registering a character did not populate the tournament board.")
        return false
    lobby.find_child("CommunityBack", true, false).pressed.emit()
    return true

func until(check, attempts := 240):
    for i in range(attempts):
        if check.call():
            return true
        await create_timer(0.025).timeout
    return false

func fail(why):
    push_error(why)
    quit(1)
