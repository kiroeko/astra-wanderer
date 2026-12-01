extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_RALLY_ORIGIN")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_RALLY_USERNAME")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_RALLY_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    if not await wait_for(func(): return lobby.get_node("%Worlds").visible, "sign in", 8000):
        return
    var same_room = OS.get_environment("ASTRA_RALLY_SAME_ROOM") == "1"
    if not same_room:
        if not await open_party_world(lobby):
            return
    else:
        lobby.find_child("PersonalWorldsMenu", true, false).pressed.emit()
        var open = lobby.find_child("OpenPersonalWorld", true, false)
        if not await wait_for(func(): return open.is_visible_in_tree() and not open.disabled, "personal-world panel", 5000):
            return
        open.pressed.emit()

    var hud = game.get_node("Interface/HUD")
    var arena = hud.get_node("%ArenaHud")
    var interact = hud.get_node("%Interact")
    var feedback = hud.get_node("%Feedback")
    if not await wait_for(func(): return arena.visible and interact.visible and "启动" in interact.text, "beacon in original world", 8000):
        return
    interact.pressed.emit()
    if not await wait_for(func(): return feedback.visible and "已启动" in feedback.text, "beacon activation", 5000):
        return
    var marker = FileAccess.open(OS.get_environment("ASTRA_RALLY_READY"), FileAccess.WRITE)
    marker.store_string("ready")
    marker.close()

    var resumed = "已接回原席位" if same_room else "已返回原世界"
    if not await wait_for(func(): return arena.visible and feedback.visible and resumed in feedback.text and not lobby.visible,
            "automatic personal-world recovery", 55000):
        return
    print("GODOT_PERSONAL_WORLD_PASS")
    quit(0)

func open_party_world(lobby: Control) -> bool:
    lobby.get_node("%PartyMenu").pressed.emit()
    var create = lobby.get_node("%CreateParty")
    var capacity = lobby.find_child("PartyCapacity", true, false)
    if not await wait_for(func(): return create.is_visible_in_tree() and not create.disabled, "party capacity", 5000):
        return false
    if capacity.max_value != 8 or capacity.min_value != 2:
        push_error("Party capacity did not reflect the expedition mode.")
        quit(1)
        return false
    capacity.value = 8
    create.pressed.emit()
    var status = lobby.get_node("%PartyStatus")
    var share = lobby.find_child("SharePartyWorld", true, false)
    if not await wait_for(func(): return "1/8" in status.text and share.is_visible_in_tree() and not share.disabled,
            "eight-seat party and share action", 5000):
        return false
    share.pressed.emit()
    print("GODOT_PARTY_WORLD_OPEN")
    return true

func wait_for(condition: Callable, phase: String, milliseconds: int) -> bool:
    var end = Time.get_ticks_msec() + milliseconds
    while Time.get_ticks_msec() < end:
        if condition.call():
            return true
        await create_timer(0.016).timeout
    push_error("Godot personal-world timeout: " + phase)
    quit(1)
    return false
