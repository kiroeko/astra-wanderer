extends SceneTree

var role: String
var marks: String
var probe
var melee: Button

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
    lobby.get_node("%Username").text = OS.get_environment("ASTRA_SEAM_USERNAME")
    lobby.get_node("%Password").text = OS.get_environment("ASTRA_SEAM_PASSWORD")
    lobby.show()
    lobby.get_node("%SignIn").pressed.emit()
    if not await wait_for(func(): return lobby.get_node("%Worlds").visible, "sign in"):
        return
    var characters = lobby.get_node("%Characters")
    for index in range(characters.item_count):
        if characters.get_item_text(index) == OS.get_environment("ASTRA_SEAM_CHARACTER"):
            characters.select(index)
            break
    lobby.JoinFixtureRoom(OS.get_environment("ASTRA_SEAM_ROOM"))
    var hud = game.get_node("Interface/HUD")
    melee = hud.get_node("%Melee")
    if not await wait_for(func(): return probe.CanWatch() and hud.get_node("%ArenaHud").visible and not lobby.visible, "join both live Godot players"):
        return
    if not probe.Watch() or not probe.SeesOnly("west-marker"):
        fail("missing original west AOI or authoritative snapshot")
        return
    if not await wait_for(func(): return probe.PrefersReachableLoot(), "reachable pickup wins over the nearer blocked pickup"):
        return
    var charged_bow = hud.get_node("%ChargedBow")
    if not await wait_for(func(): return probe.CanUseChargedBow() == (role == "a") and charged_bow.visible == (role == "a"),
            "charged shot access matches the character template"):
        return
    if not await wait_for(func(): return probe.CanUseProjectile(12) and hud.find_child("ProjectileAction12", true, false) != null,
            "authored projectile receives a Godot control"):
        return
    var test_bolt = hud.find_child("ProjectileAction12", true, false)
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
    if role == "b" and not await wait_for(func(): return marked("backpack-checked-a"), "other player inspected their backpack while waiting for pickup"):
        return
    var interact = hud.get_node("%Interact")
    if not await wait_for(func(): return interact.visible and "拾取" in interact.text, "authoritative personal drop in the Godot scene"):
        return
    interact.pressed.emit()
    if not probe.PickingUpLoot() or lobby.find_child("PendingInventory", true, false).visible:
        fail("the pickup should wait for a receipt without adding a pending item")
        return
    if role == "a":
        if not await check_unconfirmed_pickup(lobby, hud):
            return
        mark("backpack-checked-a")
    var feedback = hud.get_node("%Feedback")
    if not await wait_for(func(): return "获得 seam-mark" in feedback.text, "own confirmed drop"):
        return
    if lobby.find_child("PendingInventory", true, false).visible:
        fail("a settled pickup remained in the pending list")
        return
    mark("looted-" + role)
    if not await wait_for(func(): return marked("looted-a") and marked("looted-b"), "both personal pickups"):
        return
    if role == "a":
        if not await predict_arrow(hud.get_node("%Bow"), 8) or not await predict_arrow(test_bolt, 12) \
                or not await predict_charged_arrow(charged_bow):
            return
    # Finish the continuous-room proof before A deliberately leaves and re-enters.
    probe.StopWatchingSeam()
    mark("verified-" + role)
    if role == "a":
        if not await wait_for(func(): return marked("verified-b"), "second player stayed in the original room"):
            return
        if not await equip_and_reenter(lobby, hud):
            return
        mark("growth-verified")
    elif not await wait_for(func(): return marked("growth-verified"), "first player rejoined with the crafted equipment"):
        return

    probe.set_process(false)
    await create_timer(0.15).timeout
    print("GODOT_SEAM_PASS ", role, " ", probe.Epoch(), " ", probe.Crossed(), " ", probe.Receipts())
    quit(0)

func check_unconfirmed_pickup(lobby: Control, hud: Control) -> bool:
    hud.get_node("%OpenCommunity").pressed.emit()
    var tabs = lobby.find_child("CommunityTabs", true, false)
    if not await wait_for(func(): return lobby.visible and tabs.visible, "open the backpack during an unconfirmed pickup"):
        return false
    tabs.current_tab = 3
    var wallet = lobby.find_child("WalletBalances", true, false)
    if not await wait_for(func(): return wallet.is_visible_in_tree(), "read the confirmed inventory"):
        return false
    var pending = lobby.find_child("PendingInventory", true, false)
    var usable = lobby.find_child("ItemStacks", true, false)
    if not probe.PickingUpLoot() or pending.is_visible_in_tree():
        fail("the unconfirmed pickup was shown in the backpack or the request stopped too soon")
        return false
    for index in range(usable.item_count):
        if "seam-mark" in usable.get_item_text(index):
            fail("a drop appeared in inventory before the pickup committed")
            return false
    lobby.get_node("%Back").pressed.emit()
    return true

func equip_and_reenter(lobby: Control, hud: Control) -> bool:
    if not probe.HasCombatStats(6, 0):
        fail("pickup unexpectedly modified an admitted character")
        return false
    hud.get_node("%Leave").pressed.emit()
    var growth_menu = lobby.get_node("%GrowthMenu")
    if not await wait_for(func(): return lobby.visible and growth_menu.is_visible_in_tree() \
            and not growth_menu.disabled, "return to the lobby after collecting material"):
        return false
    growth_menu.pressed.emit()
    var summary = lobby.find_child("GrowthSummary", true, false)
    var equipment = lobby.find_child("GrowthEquipment", true, false)
    var equip = lobby.find_child("EquipGrowthItem", true, false)
    if not await wait_for(func(): return "等级 1" in summary.text and "近战 6" in summary.text \
            and not equip.disabled, "level and a confirmed crafting material"):
        return false
    equip.pressed.emit()
    if not await wait_for(func(): return "试炼徽章" in equipment.text and "近战 11" in summary.text \
            and "远程伤害 +5" in summary.text, "craft and equip from the growth panel"):
        return false
    var back = lobby.find_child("GrowthBack", true, false)
    if not await wait_for(func(): return not back.disabled, "growth request completed"):
        return false
    back.pressed.emit()
    lobby.JoinFixtureRoom(OS.get_environment("ASTRA_SEAM_ROOM"))
    if not await wait_for(func(): return not lobby.visible and probe.HasCombatStats(11, 5), "same room uses equipped combat stats"):
        return false
    print("GODOT_GROWTH_PASS equip melee=11 ranged_bonus=5")
    return true

func strike(hud = null) -> bool:
    # The lethal prediction probe measures a ready attack under fixed network
    # delay. The preceding strikes can use the normal early-input window.
    if not await wait_for(func(): return not melee.disabled and probe.Pending() == 0 \
            and (hud == null or probe.MeleeIsReady()), "ready melee control"):
        return false
    var before_receipts = probe.Receipts()
    var before_health = probe.GuardHealth()
    if hud != null:
        probe.SetSendLag(200)
    melee.pressed.emit()
    if hud != null:
        var interact = hud.get_node("%Interact")
        if not await wait_for(func(): return probe.PendingLootMarkers() == 1, "local lethal loot preview"):
            return false
        if probe.GuardHealth() != before_health or probe.Receipts() != before_receipts:
            fail("ready attack's loot preview followed authority, health %d→%d, receipts %d→%d" % \
                [before_health, probe.GuardHealth(), before_receipts, probe.Receipts()])
            return false
        interact.pressed.emit()
        if interact.visible or probe.PickingUpLoot() or probe.PendingLootMarkers() != 1:
            fail("the visual loot preview was available for pickup before the server created a drop")
            return false
    var applied = await wait_for(func(): return probe.Receipts() == before_receipts + 1 and probe.GuardHealth() < before_health, "correlated applied melee and guard damage")
    if hud != null:
        probe.SetSendLag(0)
    return applied

func predict_arrow(bow: Button, action: int) -> bool:
    if not await wait_for(func(): return not bow.disabled and probe.AuthoritativeArrows() == 0, "ready projectile control"):
        return false
    var before_receipts = probe.Receipts()
    probe.SetSendLag(200)
    bow.pressed.emit()
    if not probe.HasPredictedArrow() or probe.AuthoritativeArrows() != 0 or probe.Receipts() != before_receipts:
        fail("the local arrow waited for the authoritative launch")
        return false
    var matched = await wait_for(func(): return probe.Receipts() == before_receipts + 1 and not probe.HasPredictedArrow() \
        and probe.AuthoritativeArrows() == 1 and probe.SeesProjectile(action), "authority replaces the matching predicted flight")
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
