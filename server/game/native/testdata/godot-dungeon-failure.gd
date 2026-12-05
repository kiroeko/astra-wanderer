extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    var hud = game.get_node("Interface/HUD")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_DUNGEON_ORIGIN")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_DUNGEON_USERNAME")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_DUNGEON_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    var picker = lobby.get_node("%Activities")
    if not await wait_for(func(): return picker.item_count >= 3 and picker.is_visible_in_tree(), "selectable activities"):
        return
    var index = -1
    for i in range(picker.item_count):
        if picker.get_item_text(i) == "Combat Trial":
            index = i
            break
    if index < 0:
        fail("Missing the combat trial in the activity list.")
        return
    picker.select(index)
    picker.item_selected.emit(index)
    lobby.get_node("%ActivitySolo").pressed.emit()
    var outcome = hud.get_node("%OutcomeLabel")
    var health = hud.get_node("%PlayerHealth")
    var restart = hud.get_node("%Restart")
    if not await wait_for(func(): return not lobby.visible and health.value == 0 and outcome.is_visible_in_tree() and "挑战失败" in outcome.text,
            "terminal defeat"):
        return
    if not restart.is_visible_in_tree() or restart.text != "确定":
        fail("Defeat should show the confirmation button.")
        return
    if OS.get_environment("ASTRA_DUNGEON_AUTOMATIC") != "yes":
        restart.pressed.emit()
    if not await wait_for(func(): return not lobby.visible and restart.is_visible_in_tree() and restart.text != "确定" and health.value == 0,
            "return to the world while defeated"):
        print("Dungeon exit HUD: lobby=", lobby.visible, " confirmation=", restart.is_visible_in_tree(),
            " button=", restart.text, " health=", health.value, " outcome=", outcome.text)
        return
    print("DUNGEON_FAILURE_GODOT_PASS")
    quit(0)

func wait_for(condition: Callable, phase: String) -> bool:
    var end = Time.get_ticks_msec() + 12000
    while Time.get_ticks_msec() < end:
        if condition.call():
            return true
        await process_frame
    fail("Godot dungeon failure timeout while checking " + phase)
    return false

func fail(message: String):
    push_error(message)
    quit(1)
