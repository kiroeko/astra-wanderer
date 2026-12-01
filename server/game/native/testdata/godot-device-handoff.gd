extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    var hud = game.get_node("Interface/HUD").get_node("%ArenaHud")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_DEVICE_ORIGIN")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_DEVICE_USER")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_DEVICE_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    if OS.get_environment("ASTRA_DEVICE_ROLE") == "old":
        if not await wait_for(func(): return lobby.get_node("%Worlds").visible, "old device signs in"):
            return
        lobby.get_node("%EnterPlayerWorld").pressed.emit()
        if not await wait_for(func(): return hud.visible and not lobby.visible, "old device enters world"):
            return
        var marker = FileAccess.open(OS.get_environment("ASTRA_DEVICE_WORK") + "/old-device-connected", FileAccess.WRITE)
        marker.store_string("ready")
        marker.close()
        if not await wait_for(func(): return lobby.visible and lobby.get_node("%Login").visible and "另一台设备接管" in lobby.get_node("%Message").text,
                "old device returns to sign-in"):
            return
    else:
        var dialog = lobby.find_child("GameDeviceConfirmation", true, false)
        if not await wait_for(func(): return dialog.visible and not lobby.get_node("%Worlds").visible, "new device sees confirmation"):
            return
        dialog.get_cancel_button().pressed.emit()
        if not await wait_for(func(): return not dialog.visible and lobby.get_node("%Login").visible and "已取消接管" in lobby.get_node("%Message").text,
                "new device cancels once"):
            return
        lobby.get_node("%Password").text = OS.get_environment("ASTRA_DEVICE_PASSWORD")
        lobby.get_node("%SignIn").pressed.emit()
        if not await wait_for(func(): return dialog.visible, "new device prompts again"):
            return
        dialog.get_ok_button().pressed.emit()
        if not await wait_for(func(): return hud.visible and not lobby.visible, "new device resumes"):
            return
    quit(0)

func wait_for(condition: Callable, phase: String) -> bool:
    var end = Time.get_ticks_msec() + 21000
    while Time.get_ticks_msec() < end:
        if condition.call():
            return true
        await create_timer(0.016).timeout
    push_error("Game device handoff timeout: " + phase)
    quit(1)
    return false
