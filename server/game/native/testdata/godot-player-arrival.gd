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
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    if not await until(func(): return lobby.get_node("%Worlds").visible):
        fail("New player sign-in failed: " + lobby.get_node("%Message").text)
        return
    if lobby.get_node("%Characters").item_count != 1:
        fail("The save did not load the initialized protagonist.")
        return

    var camera = game.get_node("Camera")
    var normal_zoom = camera.zoom
    lobby.get_node("%EnterPlayerWorld").pressed.emit()
    if not await until(func(): return camera.zoom.x < normal_zoom.x * 0.8):
        fail("The first world entry did not start the opening camera.")
        return
    if not await until(func(): return camera.zoom.is_equal_approx(normal_zoom)):
        fail("The opening camera did not return to the player.")
        return
    var spawn = Vector2(-1500 * 82.0 / 1000, -11000 * 82.0 * 0.74 / 1000)
    if game.get_node("Fighters/Marin").position.distance_to(spawn) > 1.0:
        fail("The protagonist did not spawn at the authored starting position.")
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
