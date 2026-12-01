extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    var hud = game.get_node("Interface/HUD")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_REWARD_ORIGIN")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_REWARD_USERNAME")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_REWARD_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    var picker = lobby.get_node("%Activities")
    if not await wait_for(func(): return picker.item_count >= 2 and picker.is_visible_in_tree(), "selectable activities"):
        return
    var index = -1
    for i in range(picker.item_count):
        if picker.get_item_text(i) == "Exchange Trial":
            index = i
            break
    if index < 0:
        fail("Missing the exchange dungeon in the signed-in activity list.")
        return
    picker.select(index)
    picker.item_selected.emit(index)
    lobby.get_node("%ActivitySolo").pressed.emit()

    var player = game.get_node("Fighters/Marin")
    var melee = hud.get_node("%Melee")
    if not await wait_for(func(): return not lobby.visible and melee.is_visible_in_tree() and not melee.disabled, "solo dungeon connection"):
        return
    var feedback = hud.get_node("%Feedback")
    melee.pressed.emit()
    if not await wait_for(func(): return "挑战完成" in feedback.text, "authoritative dungeon clear"):
        return

    var interact = hud.get_node("%Interact")
    Input.action_press("arena_right")
    var reached = await wait_for(func(): return player.position.x >= 115.0, "moving to the reward station")
    Input.action_release("arena_right")
    if not reached or not await wait_for(func(): return interact.is_visible_in_tree() and "兑换秘境奖励" in interact.text, "nearby exchange interaction"):
        return

    interact.pressed.emit()
    var confirm = game.get_node("DungeonRewardConfirmation")
    if not confirm.visible or not "trial-token" in confirm.dialog_text or not "chosen-trophy" in confirm.dialog_text:
        fail("The exchange must disclose the cost and reward before confirmation.")
        return
    confirm.get_cancel_button().pressed.emit()
    if not await wait_for(func(): return not confirm.visible and interact.is_visible_in_tree(), "canceling the exchange"):
        return
    interact.pressed.emit()
    confirm.get_ok_button().pressed.emit()
    if not "待确认" in feedback.text:
        fail("The client did not show the provisional item before the HTTP round trip.")
        return
    if not await wait_for(func(): return "已获得" in feedback.text and "chosen-trophy" in feedback.text, "confirmed award"):
        return
    print("DUNGEON_REWARD_GODOT_PASS")
    quit(0)

func wait_for(condition: Callable, phase: String) -> bool:
    var end = Time.get_ticks_msec() + 12000
    while Time.get_ticks_msec() < end:
        if condition.call():
            return true
        await process_frame
    fail("Godot dungeon reward timeout while checking " + phase)
    return false

func fail(message: String):
    push_error(message)
    quit(1)
