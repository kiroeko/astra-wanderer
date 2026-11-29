extends SceneTree

var role: String
var marks: String
var probe
var melee: Button
var queued_predicted_pickup := false

func _initialize():
    run.call_deferred()

func run():
    role = OS.get_environment("ASTRA_SEAM_ROLE")
    marks = OS.get_environment("ASTRA_SEAM_MARKS")
    var game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    probe = load("res://GodotSeamProbe.cs").new()
    probe.Attach(game)
    root.add_child(probe)
    var lobby = game.get_node("Interface/BackendLobby")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_SEAM_HOST")
    lobby.get_node("%Email").text = OS.get_environment("ASTRA_SEAM_EMAIL")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_SEAM_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    if not await wait_for(func(): return lobby.get_node("%Worlds").visible, "sign in"):
        return
    lobby.get_node("%RoomCode").text = OS.get_environment("ASTRA_SEAM_ROOM")
    lobby.get_node("%Join").pressed.emit()
    var hud = game.get_node("Interface/HUD")
    melee = hud.get_node("%Melee")
    if not await wait_for(func(): return probe.CanWatch() and hud.get_node("%ArenaHud").visible and not lobby.visible, "join both live Godot players"):
        return
    if not probe.Watch() or not probe.SeesOnly("west-marker"):
        fail("missing original west AOI or authoritative snapshot")
        return
    var charged_bow = hud.get_node("%ChargedBow")
    if not await wait_for(func(): return probe.CanUseChargedBow() == (role == "a") and charged_bow.visible == (role == "a"),
            "charged shot access matches the character template"):
        return
    mark("ready-" + role)
    if not await wait_for(func(): return marked("ready-a") and marked("ready-b"), "other player ready"):
        return
    if role == "b":
        if not await wait_for(func(): return marked("crossed-a"), "first player crossing"):
            return
        if probe.X() >= 8000 or probe.Crossed() != 0 or not probe.SeesOnly("west-marker"):
            fail("second player crossed before the first")
            return

    if not await strike():
        return
    Input.action_press("arena_right")
    var across = await wait_for(func(): return probe.X() >= 8220, "walking east across the seam")
    Input.action_release("arena_right")
    if not across or not await wait_for(func(): return probe.SeesOnly("east-marker"), "east AOI replacement"):
        return
    if not await strike():
        return
    if probe.GuardHealth() <= 0 or probe.Crossed() <= 0:
        fail("guard failed to remain alive through both sides of this crossing")
        return
    mark("crossed-" + role)
    if role == "a":
        if not await wait_for(func(): return marked("crossed-b"), "second player crossing"):
            return
        for attempt in range(10):
            if probe.GuardHealth() == 0:
                break
            if not await strike(hud if probe.ExpectsLethal() else null):
                return

    if not await wait_for(func(): return probe.GuardHealth() == 0, "original guard defeat"):
        return
    if role == "a":
        if not await wait_for(func(): return marked("intent-accepted-a"), "server accepted pickup before drop persistence"):
            return
        Input.action_press("arena_right")
        var left_range = await wait_for(func(): return probe.X() >= probe.GuardX() + 1700, "out of pickup range before drop persistence")
        Input.action_release("arena_right")
        if not left_range:
            return
        mark("outside-pickup-a")
    var interact = hud.get_node("%Interact")
    if not queued_predicted_pickup:
        if role == "a":
            fail("the lethal windup did not queue a local pickup intent")
            return
        if not await wait_for(func(): return interact.visible and "拾取" in interact.text, "personal drop in the Godot scene"):
            return
        interact.pressed.emit()
    var progress = hud.get_node("%ExplorationProgress")
    if not await wait_for(func(): return progress.visible and "经验 100" in progress.text, "own claimed experience"):
        return
    mark("looted-" + role)
    if not await wait_for(func(): return marked("looted-a") and marked("looted-b"), "both personal pickups"):
        return
    if role == "a":
        if not await predict_arrow(hud.get_node("%Bow")) or not await predict_charged_arrow(charged_bow):
            return
    # Let the other engine see both markers before either connection closes.
    probe.set_process(false)
    await create_timer(0.15).timeout
    print("GODOT_SEAM_PASS ", role, " ", probe.Epoch(), " ", probe.Crossed(), " ", probe.Receipts())
    quit(0)

func strike(hud = null) -> bool:
    if not await wait_for(func(): return not melee.disabled and probe.Pending() == 0, "ready melee control"):
        return false
    var before_receipts = probe.Receipts()
    var before_health = probe.GuardHealth()
    if hud != null:
        probe.SetSendLag(200)
    melee.pressed.emit()
    if hud != null:
        var interact = hud.get_node("%Interact")
        if not await wait_for(func(): return probe.PendingLootMarkers() == 1 and interact.visible, "local lethal loot preview"):
            return false
        if probe.GuardHealth() != before_health or probe.Receipts() != before_receipts:
            fail("loot was previewed after authority had already decided damage")
            return false
        interact.pressed.emit()
        if probe.PendingLootMarkers() != 0 or not "正在拾取 seam-mark × 1 · 待确认" in hud.get_node("%Feedback").text:
            fail("pressing pickup did not immediately hide the provisional marker and queue the intent")
            return false
        queued_predicted_pickup = true
    var applied = await wait_for(func(): return probe.Receipts() == before_receipts + 1 and probe.GuardHealth() < before_health, "correlated applied melee and guard damage")
    if hud != null:
        probe.SetSendLag(0)
    return applied

func predict_arrow(bow: Button) -> bool:
    if not await wait_for(func(): return not bow.disabled, "ready bow control"):
        return false
    var before_receipts = probe.Receipts()
    probe.SetSendLag(200)
    bow.pressed.emit()
    if not probe.HasPredictedArrow() or probe.AuthoritativeArrows() != 0 or probe.Receipts() != before_receipts:
        fail("the local arrow waited for the authoritative launch")
        return false
    var matched = await wait_for(func(): return probe.Receipts() == before_receipts + 1 and not probe.HasPredictedArrow() \
        and probe.AuthoritativeArrows() == 1, "the authoritative arrow replaces the local one")
    probe.SetSendLag(0)
    return matched

func predict_charged_arrow(bow: Button) -> bool:
    if not await wait_for(func(): return not bow.disabled and probe.AuthoritativeArrows() == 0, "ready charged bow control"):
        return false
    var before_receipts = probe.Receipts()
    probe.SetSendLag(200)
    bow.pressed.emit()
    if not probe.HasPredictedCharge() or probe.HasPredictedArrow() or probe.AuthoritativeArrows() != 0 \
            or probe.Receipts() != before_receipts:
        fail("the local draw did not start immediately before the shot was released")
        return false
    if not await wait_for(func(): return probe.HasPredictedArrow() and not probe.HasPredictedCharge() \
            and probe.AuthoritativeArrows() == 0, "local charged release ahead of authority"):
        return false
    var matched = await wait_for(func(): return probe.Receipts() == before_receipts + 1 and not probe.HasPredictedArrow() \
        and probe.AuthoritativeArrows() == 1 and bow.disabled, "the charged arrow reconciles into its cooldown")
    probe.SetSendLag(0)
    return matched

func mark(label: String):
    var file = FileAccess.open(marks.path_join(label), FileAccess.WRITE)
    if file:
        file.store_string("ready")
        file.close()

func marked(label: String) -> bool:
    return FileAccess.file_exists(marks.path_join(label))

func wait_for(condition: Callable, phase: String) -> bool:
    var end = Time.get_ticks_msec() + 8000
    while Time.get_ticks_msec() < end:
        if probe.Failure() != "":
            fail(probe.Failure())
            return false
        if condition.call():
            return true
        await create_timer(0.016).timeout
    fail("timeout: " + phase + ", authority x " + str(probe.X()) + ", guard " + str(probe.GuardHealth()))
    return false

func fail(message: String):
    Input.action_release("arena_right")
    push_error("Godot seam participant " + role + ": " + message)
    quit(1)
