extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var hud = game.get_node("Interface/HUD")
    var arena = hud.get_node("%ArenaHud")
    var connection = hud.get_node("%Connection")
    var message = hud.get_node("%ConnectionMessage")
    var cancel = hud.get_node("%CancelOnlineSeat")
    var retry = hud.get_node("%Connect")
    var block = OS.get_environment("ASTRA_SMOKE_UDP_BLOCK")
    if not await until(func(): return arena.visible, 5):
        finish("Godot did not enter the arena: " + message.text)
        return

    for attempt in range(2):
        var marker = FileAccess.open(block, FileAccess.WRITE)
        if marker == null:
            finish("Could not pause the UDP test relay.")
            return
        marker.close()
        if not await until(func(): return connection.visible and "恢复原席位" in message.text, 14):
            finish("The blackout did not enter automatic recovery: " + message.text)
            return
        if not retry.disabled or not cancel.visible or cancel.disabled:
            finish("The automatic recovery UI did not offer cancellation.")
            return
        if attempt == 1:
            cancel.pressed.emit()
        if DirAccess.remove_absolute(block) != OK:
            finish("Could not resume the UDP test relay.")
            return
        if attempt == 0 and not await until(func(): return arena.visible, 8):
            finish("Godot did not automatically resume: " + message.text)
            return

    await create_timer(1.5).timeout
    if arena.visible or retry.disabled or "已取消自动重连" not in message.text:
        finish("The client rejoined after automatic recovery was cancelled: " + message.text)
        return
    print("Godot automatically resumed after UDP loss and cancelled recovery on request.")
    quit(0)

func until(condition, seconds):
    var end = Time.get_ticks_msec() + int(1000 * seconds)
    while Time.get_ticks_msec() < end:
        if condition.call():
            return true
        await create_timer(0.025).timeout
    return condition.call()

func finish(message):
    printerr(message)
    quit(1)
