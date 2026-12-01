extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    var hud = game.get_node("Interface/HUD")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_REVIVAL_ORIGIN")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_REVIVAL_USERNAME")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_REVIVAL_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    var player = game.get_node("Fighters/Marin")
    var revive = hud.get_node("%Restart")
    var health = hud.get_node("%PlayerHealth")
    var authored = Vector2(-1500 * 82.0 / 1000, -11000 * 82.0 * 0.74 / 1000)
    if not await until(func(): return not lobby.visible and revive.is_visible_in_tree() and health.value == 0):
        fail("The defeated tutorial formation did not show its revival button.")
        return
    if player.position.distance_to(authored) > 1.0:
        fail("Signing in while defeated moved the tutorial character.")
        return
    revive.pressed.emit()
    if not await until(func(): return health.value > 0 and not revive.is_visible_in_tree()):
        fail("The authoritative revival was not reflected in the health bar.")
        return
    if player.position.distance_to(authored) > 1.0:
        fail("The required tutorial used the saved beacon instead of reviving in place.")
        return
    print("TUTORIAL_REVIVAL_GODOT_PASS")
    quit(0)

func until(condition):
    var expires = Time.get_ticks_msec() + 12000
    while Time.get_ticks_msec() < expires:
        if condition.call():
            return true
        await process_frame
    return false

func fail(message):
    push_error(message)
    quit(1)
