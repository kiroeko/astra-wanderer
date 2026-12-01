extends SceneTree

func _initialize():
    run.call_deferred()

func run():
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    var lobby = game.get_node("Interface/BackendLobby")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_HOME_ORIGIN")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_HOME_USER")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_HOME_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    if not await wait_for(func(): return lobby.get_node("%Worlds").visible, "sign in"):
        return
    lobby.find_child("PersonalWorldsMenu", true, false).pressed.emit()
    var home = lobby.find_child("OpenOwnHome", true, false)
    if not await wait_for(func(): return home.is_visible_in_tree() and not home.disabled, "home entry"):
        return
    home.pressed.emit()
    var hud = game.get_node("Interface/HUD")
    var interact = hud.get_node("%Interact")
    if not await wait_for(func(): return interact.is_visible_in_tree() and "家园花盆箱" in interact.text, "home and starter chest"):
        return
    interact.pressed.emit()
    var feedback = hud.get_node("%Feedback")
    if not await wait_for(func(): return "已获得 forest-planter" in feedback.text, "starter furniture granted"):
        return
    var place = hud.get_node("%PlaceFurniture")
    if not await wait_for(func(): return place.is_visible_in_tree() and not place.disabled, "place control"):
        return
    place.pressed.emit()
    if not await wait_for(func(): return "左键确认位置" in feedback.text, "placement mode"):
        return
    var ground = game.get_node("Ground")
    var click = InputEventMouseButton.new()
    click.position = ground.get_global_transform_with_canvas() * Vector2(57, 31)
    click.button_index = MOUSE_BUTTON_LEFT
    click.pressed = true
    root.push_input(click, true)
    var reclaim = hud.get_node("%ReclaimFurniture")
    if not await wait_for(func(): return "家具已摆放" in feedback.text and reclaim.is_visible_in_tree() and not reclaim.disabled, "placed furniture in reach"):
        print("placement feedback: ", feedback.text, ", pointer: ", click.position, ", hovered: ", root.gui_get_hovered_control())
        return
    reclaim.pressed.emit()
    if not await wait_for(func(): return "家具已放回背包" in feedback.text, "furniture returned"):
        return
    quit(0)

func wait_for(condition: Callable, phase: String) -> bool:
    var end = Time.get_ticks_msec() + 12000
    while Time.get_ticks_msec() < end:
        if condition.call():
            return true
        await create_timer(0.016).timeout
    push_error("Godot furnishing timeout: " + phase)
    quit(1)
    return false
