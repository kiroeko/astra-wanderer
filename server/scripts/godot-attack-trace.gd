extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var seat = OS.get_environment("ASTRA_TRACE_SEAT")
    var ready_path = OS.get_environment("ASTRA_TRACE_READY_FILE")
    var start_path = OS.get_environment("ASTRA_TRACE_START_FILE")
    var room = OS.get_environment("ASTRA_TRACE_ROOM")
    if seat not in ["attacker", "observer"] or ready_path.is_empty() or start_path.is_empty() or room.is_empty():
        fail("Set the seat, room and both combat trace barrier paths.")
        return

    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_SMOKE_ORIGIN")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_SMOKE_USERNAME")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_SMOKE_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    if not await until(func(): return lobby.get_node("%Worlds").visible):
        fail("Account lobby sign-in did not complete.")
        return
    lobby.get_node("%RoomCode").text = room
    lobby.get_node("%Join").pressed.emit()

    var hud = game.get_node("Interface/HUD")
    var health = hud.get_node("%TargetHealth")
    if not await until(func(): return hud.get_node("%ArenaHud").visible and health.value > 0):
        fail("The client did not join the arena or see its target.")
        return
    var ready = FileAccess.open(ready_path, FileAccess.WRITE)
    if ready == null:
        fail("Cannot write the combat trace readiness barrier.")
        return
    ready.store_string(seat)
    ready.close()

    var teammate = game.get_node("Fighters/Teammate")
    if not await until(func(): return FileAccess.file_exists(start_path) and teammate.visible):
        fail("The other client and combat trace start barrier did not arrive.")
        return

    var health_before = health.value
    if seat == "attacker":
        var player = game.get_node("Fighters/Marin")
        var target = game.get_node("Fighters/SparringDummy")
        if not await approach(player, target):
            fail("The controlled fighter could not reach melee range.")
            return
        if not await until(func(): return not hud.get_node("%Melee").disabled):
            fail("The melee control did not become available.")
            return
        var key = InputEventKey.new()
        key.physical_keycode = KEY_SPACE
        key.pressed = true
        Input.parse_input_event(key)
        Input.flush_buffered_events()
        if not await until(func(): return player.get("IsWindingUp") == true, 2000):
            fail("The attack key did not trigger a local windup.")
            return
        key.pressed = false
        Input.parse_input_event(key)
        Input.flush_buffered_events()
        if health.value != health_before:
            fail("Target health changed on the local windup.")
            return
    if not await until(func(): return health.value < health_before, 30000):
        fail("The authoritative hit did not reach this seat.")
        return
    if not await until(func():
        return game.HasCombatTraceStage("windup_authority_received") and game.HasCombatTraceStage("windup_drawn") \
            and (seat == "observer" or (game.HasCombatTraceStage("receipt") and game.HasCombatTraceStage("strike_presented") \
                and game.HasCombatTraceStage("impact_authority_received")))
    ):
        fail("The authoritative windup or client receipt did not reach the trace.")
        return

    print("GODOT-COMBAT-TRACE PASS ", seat)
    quit()

func approach(player, target):
    var movement = ["arena_right", "arena_left", "arena_down", "arena_up"]
    var reached = await until(func():
        var difference: Vector2 = target.position - player.position
        if difference.length() < 22:
            return true
        var directions = [difference.x > 7, difference.x < -7, difference.y > 7, difference.y < -7]
        for index in movement.size():
            if directions[index]:
                Input.action_press(movement[index])
            else:
                Input.action_release(movement[index])
        return false
    )
    for key in movement:
        Input.action_release(key)
    return reached

func until(condition, timeout_ms = 15000):
    var deadline = Time.get_ticks_msec() + timeout_ms
    while Time.get_ticks_msec() < deadline:
        if condition.call():
            return true
        await process_frame
    return false

func fail(reason):
    push_error(reason)
    quit(1)
