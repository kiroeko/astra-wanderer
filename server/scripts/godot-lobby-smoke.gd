extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_SMOKE_ORIGIN")
    lobby.get_node("%Email").text = "godot-smoke@example.test"
    lobby.get_node("%Password").text = "Temporary.Lobby.Fixture.123"
    lobby.get_node("%DisplayName").text = "Smoke Player"
    lobby.show()
    lobby.get_node("%Register").pressed.emit()
    if not await until(func(): return lobby.get_node("%Worlds").visible):
        fail("Account lobby sign-in failed: " + lobby.get_node("%Message").text)
        return

    var modes = lobby.get_node("%Modes")
    for i in range(modes.item_count):
        if modes.get_item_text(i).begins_with("林地探索"):
            modes.select(i)
            break
    if not modes.get_item_text(modes.selected).begins_with("林地探索"):
        fail("Expedition was missing from the mode selector.")
        return
    lobby.get_node("%CharacterName").text = "Smoke Character"
    lobby.get_node("%CreateCharacter").pressed.emit()
    if not await until(func(): return lobby.get_node("%Characters").get_item_text(0) == "Smoke Character"):
        fail("The new character was absent from the lobby.")
        return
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
    print("Godot game lobby and expedition scene passed.")
    quit(0)

func until(check):
    for i in range(240):
        if check.call():
            return true
        await create_timer(0.025).timeout
    return false

func fail(why):
    push_error(why)
    quit(1)
