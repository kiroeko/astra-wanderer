extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_ARRIVAL_ORIGIN")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_ARRIVAL_USERNAME")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_ARRIVAL_PASSWORD")
    var camera = game.get_node("Camera")
    var normal_zoom = camera.zoom
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    if not await until(func(): return camera.zoom.x < normal_zoom.x * 0.8):
        fail("Sign-in did not enter the required quest: " + lobby.get_node("%Message").text)
        return
    if not await until(func(): return camera.zoom.is_equal_approx(normal_zoom)):
        fail("The opening camera did not return to the player.")
        return
    var spawn = Vector2(-1500 * 82.0 / 1000, -11000 * 82.0 * 0.74 / 1000)
    var player = game.get_node("Fighters/Marin")
    if player.position.distance_to(spawn) > 1.0:
        fail("The protagonist did not spawn at the authored starting position.")
        return

    var hud = game.get_node("Interface/HUD")
    Input.action_press("arena_down")
    var reached = await until(func(): return player.position.y >= -9250 * 82.0 * 0.74 / 1000)
    Input.action_release("arena_down")
    if not reached or not await until(func(): return "新手教程已完成" in hud.get_node("%Feedback").text):
        fail("The authoritative waypoint did not complete the required quest at %s: %s." %
            [player.position, hud.get_node("%Feedback").text])
        return

    hud.get_node("%Leave").pressed.emit()
    if not await until(func(): return lobby.visible):
        fail("The completed tutorial did not release and save its seat.")
        return
    await create_timer(0.5).timeout
    print("PLAYER_ARRIVAL_GODOT_PASS")
    quit(0)

func until(condition):
    var expires = Time.get_ticks_msec() + 10000
    while Time.get_ticks_msec() < expires:
        if condition.call():
            return true
        await process_frame
    return false

func fail(message):
    push_error(message)
    quit(1)
