extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_VISIT_ORIGIN")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_VISIT_USER")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_VISIT_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    if not await wait_for(func(): return lobby.get_node("%Worlds").visible, "sign in"):
        return
    lobby.find_child("PersonalWorldsMenu", true, false).pressed.emit()
    var worlds = lobby.find_child("PersonalWorldList", true, false)
    var visit = lobby.find_child("VisitPersonalWorld", true, false)
    if not await wait_for(func(): return worlds.item_count == 2 and visit.is_visible_in_tree() and not visit.disabled, "approved world list"):
        return
    worlds.select(1)
    worlds.item_selected.emit(1)
    visit.pressed.emit()
    var hud = game.get_node("Interface/HUD")
    var arena = hud.get_node("%ArenaHud")
    if not await wait_for(func(): return arena.visible and not lobby.visible, "guest joined"):
        return
    var marker = FileAccess.open(OS.get_environment("ASTRA_VISIT_READY"), FileAccess.WRITE)
    marker.store_string("ready")
    marker.close()
    var feedback = hud.get_node("%Feedback")
    if not await wait_for(func(): return arena.visible and feedback.visible and "世界主人已下线，已回到自己的世界。" in feedback.text,
            "visitor returned to their own world"):
        return
    quit(0)

func wait_for(condition: Callable, phase: String) -> bool:
    var end = Time.get_ticks_msec() + 15000
    while Time.get_ticks_msec() < end:
        if condition.call():
            return true
        await create_timer(0.016).timeout
    push_error("Godot visit return timeout: " + phase)
    quit(1)
    return false
