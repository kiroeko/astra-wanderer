extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    var hud = game.get_node("Interface/HUD")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_RETRY_ORIGIN")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_RETRY_USERNAME")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_RETRY_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    var picker = lobby.get_node("%Activities")
    if not await wait_for(func(): return picker.item_count >= 3 and picker.is_visible_in_tree(), "selectable activities"):
        return
    var index = -1
    for i in range(picker.item_count):
        if picker.get_item_text(i) == "Retry Trial":
            index = i
            break
    if index < 0:
        fail("The retry trial is missing.")
        return
    picker.select(index)
    picker.item_selected.emit(index)
    lobby.get_node("%ActivitySolo").pressed.emit()

    var retry = hud.get_node("%Restart")
    var confirm = game.get_node("DungeonRetryConfirmation")
    if not await wait_for(func(): return not lobby.visible and retry.is_visible_in_tree() and "再战" in retry.text and not retry.disabled, "offer after wipe"):
        return
    retry.pressed.emit()
    if not confirm.visible or not "retry-stone" in confirm.dialog_text or not "起点" in confirm.dialog_text:
        fail("The offer did not disclose the price and return location.")
        return
    confirm.get_cancel_button().pressed.emit()
    await create_timer(0.5).timeout
    if confirm.visible or not retry.is_visible_in_tree() or retry.disabled:
        fail("Canceling the offer changed the failed attempt.")
        return
    retry.pressed.emit()
    confirm.get_ok_button().pressed.emit()
    var feedback = hud.get_node("%Feedback")
    if not await wait_for(func(): return "第 2 次挑战" in feedback.text, "restarted challenge"):
        return
    if not await wait_for(func(): return not retry.is_visible_in_tree(), "no second paid retry allowed"):
        return
    print("DUNGEON_RETRY_GODOT_PASS")
    quit(0)

func wait_for(condition: Callable, phase: String) -> bool:
    var end = Time.get_ticks_msec() + 12000
    while Time.get_ticks_msec() < end:
        if condition.call():
            return true
        await process_frame
    fail("Godot dungeon retry timeout while checking " + phase)
    return false

func fail(message: String):
    push_error(message)
    quit(1)
