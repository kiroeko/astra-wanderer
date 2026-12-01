extends SceneTree

var role := OS.get_environment("ASTRA_SKYWAY_ROLE")
var marks := OS.get_environment("ASTRA_SKYWAY_MARKS")
var game
var lobby: Control
var body: CharacterBody3D
var chunks: Node3D

func _initialize():
    run.call_deferred()

func run():
    game = load("res://Arena.tscn").instantiate()
    root.add_child(game)
    lobby = game.get_node("Interface/BackendLobby")
    lobby.get_node("%Origin").text = OS.get_environment("ASTRA_SKYWAY_HOST")
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_SKYWAY_USERNAME")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_SKYWAY_PASSWORD")
    lobby.show()
    if role == "upload" and cached_reports() != 1:
        fail("restart did not retain the correction cache")
        return
    lobby.get_node("%SignIn").pressed.emit()
    var hud = game.get_node("Interface/HUD")
    if role == "upload":
        var dialog = lobby.find_child("GameDeviceConfirmation", true, false)
        if not await wait_for(func(): return dialog.visible, "show account takeover after the previous process exits"):
            return
        dialog.get_ok_button().pressed.emit()
        if not await wait_for(func(): return not lobby.visible and hud.get_node("%ArenaHud").visible, "continue from the saved world"):
            return
        hud.get_node("%Leave").pressed.emit()
        if await wait_for(func(): return lobby.visible and cached_reports() == 0, "return to the lobby and upload the cache"):
            print("SKYWAY_CORRECTION_REPORTED")
            quit(0)
        return
    if not await wait_for(func(): return lobby.get_node("%Worlds").visible, "sign in"):
        return
    lobby.get_node("%ActivityMultiplayer").pressed.emit()
    if not await wait_for(func(): return (game.has_node("SpatialExploration/SceneChunks/Camp") and
            hud.get_node("%ArenaHud").visible and not lobby.visible and game.SkywayHeight() > -5000), "join and stream the camp"):
        return
    body = game.get_node("SpatialExploration/Explorer")
    chunks = game.get_node("SpatialExploration/SceneChunks")
    if not await wait_for(func(): return (chunks.has_node("TerrainOverview") and
            chunks.get_world_3d().environment.fog_enabled and not chunks.get_node("TerrainOverview/camp").visible),
            "load the overview and fog, and let detailed camp cover its low-detail tile"):
        return
    var epoch: String = game.SkywayEpoch()
    if role == "lower":
        if not await travel("arena_down", func(): return body.position.z >= 3.7, "walk around west ramp"):
            return
    if not await travel("arena_right", func(): return body.position.x >= -0.36, "cross the ground seam"):
        return
    if role == "lower":
        if not await travel("arena_up", func(): return body.position.z <= 0.13, "walk under bridge"):
            return
        Input.action_press("arena_right")
        await create_timer(0.055).timeout
        Input.action_release("arena_right")
    var upper = role == "upper"
    if not await wait_for(func(): return ((game.SkywayHeight() >= 3800 if upper else abs(game.SkywayHeight()) < 100)
            and game.SkywayGuardHealth(0) == 45 and game.SkywayGuardHealth(1) == 45
            and game.SkywayVisiblePlayers() == 2), "two actors at separate bridge heights"):
        return
    mark("ready-" + role)
    if not await wait_for(func(): return marked("ready-upper") and marked("ready-lower"), "both on the bridge column"):
        return
    var hit = 1 if upper else 0
    if not upper and not await wait_for(func(): return marked("hit-upper"), "upper strike"):
        return
    hud.get_node("%Melee").pressed.emit()
    if not await wait_for(func(): return game.SkywayGuardHealth(hit) == 30, "one hit on this level"):
        return
    if game.SkywayGuardHealth(1 - hit) != (45 if upper else 30):
        fail("attack affected the wrong height or hit twice")
        return
    mark("hit-" + role)
    if upper:
        if not await wait_for(func(): return marked("hit-lower"), "lower strike"):
            return
        if not await travel("spatial_rise", func(): return body.position.y >= 14.2, "rise from bridge"):
            return
        if not await travel("arena_right", func(): return body.position.x >= 11.1, "fly across the eastern seam"):
            return
        if not await travel("arena_up", func(): return body.position.z <= -2.85, "approach elevated ledge"):
            return
        if not await wait_for(func(): return (game.SkywayHeight() >= 14000 and game.SkywayVisiblePlayers() == 1
                and chunks.has_node("Ledge") and not chunks.has_node("Camp") and chunks.has_node("CampProxy")),
                "replace the western camp with a proxy and switch vertical AOI"):
            return
        Input.action_press("spatial_flight")
        await create_timer(0.06).timeout
        Input.action_release("spatial_flight")
        if not await wait_for(func(): return (body.is_on_floor() and abs(body.position.y - 10.0) < 0.1
                and abs(game.SkywayHeight() - 10000) < 100), "land on the streamed ledge"):
            return
        mark("landed")
        if not await reject_crossing(hud):
            return
        if not await descend_into_cave():
            return
    elif not await wait_for(func(): return marked("landed"), "partner landed"):
        return
    if epoch != game.SkywayEpoch():
        fail("chunk transition replaced the room")
        return
    print("SKYWAY_GODOT_PASS ", role, " ", epoch, " ", game.SkywayActor(), " ", game.SkywayMapRevision(), " ", game.SkywayInstance())
    quit(0)

func reject_crossing(hud: Control) -> bool:
    # Advance two known poses through the real Godot/GNS movement path. Stop
    # local capsule motion so the coordinates in the diagnosis are exact.
    body.get_parent().set_physics_process(false)
    body.position = Vector3(12.2, 0, 0)
    if not await wait_for(func(): return game.SkywayAcceptedPosition() == Vector3i(12200, 0, 0), "accept the pose beside the vault"):
        return false
    body.position = Vector3(19.5, 0, 0)
    var feedback = hud.get_node("%Feedback")
    if not await wait_for(func(): return feedback.text == "无法进入该区域。" and abs(body.position.x - 12.2) < 0.01, "apply the vault correction"):
        return false
    return await wait_for(func(): return cached_reports() == 1, "cache the correction while in the room")

func descend_into_cave() -> bool:
    body.position = Vector3(12.2, 0, -8)
    if not await wait_for(func(): return game.SkywayAcceptedPosition() == Vector3i(12200, 0, -8000), "approach the shaft from outside the vault"):
        return false
    body.position = Vector3(20.5, 0, -8)
    if not await wait_for(func(): return game.SkywayAcceptedPosition() == Vector3i(20500, 0, -8000), "reach the surface beside the shaft"):
        return false
    if chunks.has_node("Cave") or game.SkywayGuardHealth(3) >= 0:
        fail("passing over the cave should leave its detail and guards cold")
        return false
    body.position = Vector3(21, 0, -8)
    if not await wait_for(func(): return chunks.has_node("Cave") and game.SkywayAcceptedPosition() == Vector3i(21000, 0, -8000),
            "prefetch the cave at the terrain-only trigger"):
        return false
    if game.SkywaySpace() != 0 or game.SkywayGuardHealth(3) >= 0:
        fail("prefetch must not publish the cave guard on the surface")
        return false
    body.position = Vector3(22.5, 0, -8)
    if not await wait_for(func(): return game.SkywayAcceptedPosition() == Vector3i(22500, 0, -8000), "reach the shaft opening"):
        return false
    body.get_parent().set_physics_process(true)
    if not await wait_for(func(): return (body.is_on_floor() and abs(body.position.y + 4.3) < 0.12 and
            game.SkywaySpace() == 1 and game.SkywayGuardHealth(3) == 45 and
            chunks.get_node("TerrainOverview/camp").visible and not chunks.has_node("CampProxy") and
            root.get_camera_3d().position.y < -1), "fall onto the loaded cave floor and keep only the distant overview"):
        return false
    if not await travel("spatial_rise", func(): return body.position.y >= 0.45, "fly up through the shaft"):
        return false
    return await wait_for(func(): return game.SkywaySpace() == 0 and game.SkywayGuardHealth(3) < 0, "return to the surface AOI")

func cached_reports() -> int:
    var directory := "user://analytics/pose"
    var count := 0
    for scope in DirAccess.get_directories_at(directory):
        for file in DirAccess.get_files_at(directory.path_join(scope)):
            if file.ends_with(".json"):
                count += 1
    return count

func travel(action: String, condition: Callable, label: String) -> bool:
    Input.action_press(action)
    var passed = await wait_for(condition, label)
    Input.action_release(action)
    return passed

func wait_for(condition: Callable, label: String) -> bool:
    var until = Time.get_ticks_msec() + 8500
    while not condition.call():
        if Time.get_ticks_msec() >= until:
            fail(label)
            return false
        await process_frame
    return true

func mark(key: String):
    var file = FileAccess.open(marks.path_join(key), FileAccess.WRITE)
    file.store_string("ready")

func marked(key: String) -> bool:
    return FileAccess.file_exists(marks.path_join(key))

func fail(label: String):
    push_error("Skyway %s: %s, local=%s, server_y=%s, lobby=%s" % [
        role, label, str(body.position) if is_instance_valid(body) else "pending", game.SkywayHeight(), lobby.get_node("%Message").text
    ])
    quit(1)
