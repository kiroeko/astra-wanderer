#include <astra/sim/arena.hpp>

#include <algorithm>
#include <cstdlib>
#include <iostream>
#include <limits>
#include <string_view>

namespace {

using namespace astra::sim;

void require(bool condition, std::string_view message) {
    if (!condition) {
        std::cerr << message << '\n';
        std::exit(EXIT_FAILURE);
    }
}

void movement_and_range() {
    require(step_move({}, {1, 0}, 1'000) == Position{1'000, 0}, "Cardinal movement must use full speed.");
    require(step_move({}, {1, -1}, 1'000) == Position{707, -707}, "Diagonal movement must be normalized.");
    require(is_in_range({}, {300, 400}, 500), "Points on the attack radius must be in range.");
    require(!is_in_range({}, {301, 400}, 500), "Attack range must be circular.");

    constexpr auto high = std::numeric_limits<std::int32_t>::max();
    constexpr auto low = std::numeric_limits<std::int32_t>::min();
    require(step_move({high, low}, {1, -1}, 1'000) == Position{high, low},
            "Movement must handle coordinate limits.");
    require(!is_in_range({low, low}, {high, high}, high), "Distant coordinates must not overflow range checks.");
}

void npc_chase_and_dodge() {
    ArenaConfig config;
    config.npc.spawn = {1'200, 0};
    config.npc.move_units_per_tick = 250;
    config.npc.melee.range = 1'000;
    config.npc.melee.windup_ticks = 2;
    Arena arena(config);

    arena.step();
    require(arena.snapshot().npc.position == Position{950, 0}, "NPC should approach an out-of-range player.");
    arena.step();
    require(arena.snapshot().npc.attack_impact_tick == 4, "NPC should start a windup when in range.");
    require(arena.events().size() == 1 &&
                arena.events().front() == CombatEvent{CombatEventKind::attack_started, 2, Combatant::npc, Combatant::player},
            "Windup should publish an attack-start event.");

    arena.step({.move = {-1, 0}});
    arena.step();
    require(arena.snapshot().player.health == config.player.max_health, "Leaving range during windup must dodge the hit.");
    require(arena.events().size() == 1 &&
                arena.events().front() == CombatEvent{CombatEventKind::attack_missed, 4, Combatant::npc, Combatant::player},
            "The attack must miss if its target is out of range on the impact tick.");
}

void player_attack_cooldown_and_buff() {
    ArenaConfig config;
    config.npc.spawn = {500, 0};
    config.npc.move_units_per_tick = 0;
    config.npc.melee.range = 0;
    config.player.melee.windup_ticks = 0;
    config.player.melee.cooldown_ticks = 2;
    config.attack_buff_duration_ticks = 2;
    Arena arena(config);

    arena.step({.move = {1, 0}, .attack = true, .activate_attack_buff = true});
    require(arena.snapshot().player.position == Position{80, 0}, "The player can move and attack on the same tick.");
    require(arena.snapshot().npc.health == 35, "Buffed attacks must deal 15 damage.");

    arena.step({.attack = true});
    require(arena.snapshot().npc.health == 35 && arena.events().empty(), "Cooldown must block a second attack.");
    require(arena.snapshot().player.attack_damage == 15, "The buff must remain active for its configured duration.");

    arena.step({.attack = true});
    require(arena.snapshot().player.attack_damage == 10 && arena.snapshot().npc.health == 25,
            "Buff expiry must restore base damage while preserving damage already dealt.");
}

void same_tick_ko() {
    ArenaConfig config;
    config.player.max_health = 10;
    config.npc.max_health = 10;
    config.npc.spawn = {900, 0};
    config.player.melee.windup_ticks = 0;
    config.npc.melee.windup_ticks = 0;
    config.npc.melee.damage = 10;
    Arena arena(config);

    arena.step({.attack = true});
    const auto defeated = arena.snapshot();
    require(defeated.player.health == 0 && defeated.npc.health == 0,
            "Simultaneous lethal attacks must both land, including when the target is exactly in range.");
    require(arena.events().size() == 6, "Each fighter should emit attack-start, hit, and defeat events.");

    arena.step({.move = {1, 0}, .attack = true});
    require(arena.snapshot().player.position == defeated.player.position && arena.events().empty(),
            "A defeated fighter must stop moving and attacking.");
}

void stats_drive_movement_reach_and_health() {
    ArenaConfig config;
    config.player.max_health = 100;
    config.npc.spawn = {1'500, 0};
    config.npc.move_units_per_tick = 0;
    config.npc.melee.range = 0;
    config.player.melee.windup_ticks = 1;
    Arena arena(config);
    (void)arena.apply_buff(Combatant::player, {
        .type = 10,
        .modifiers = {{"move_units_per_tick", 20}, {"attack_range", 1'000}},
        .duration_ticks = 2,
    }, 10);

    arena.step({.move = {1, 0}, .attack = true});
    const auto started = arena.snapshot().player;
    require(started.position.x == 100 && started.attack_range == 2'000 && started.attack_impact_tick == 2,
            "Effective movement and reach must govern the actual simulation.");
    arena.step();
    require(arena.snapshot().npc.health == config.npc.max_health && arena.events().size() == 1 &&
                arena.events().front().kind == CombatEventKind::attack_missed,
            "An attack must miss if reach expires before impact.");

    const auto injury = arena.apply_buff(Combatant::player, {
        .type = 11, .modifiers = {{"max_health", -40}},
    }, 11);
    require(arena.snapshot().player.health == 60 && arena.snapshot().player.max_health == 60,
            "Lowering maximum health must clamp current health.");
    require(arena.buffs(Combatant::player).size() == 1 && arena.remove_buff(Combatant::player, injury),
            "A caller must be able to inspect and remove an arena buff.");
    require(arena.snapshot().player.health == 60 && arena.snapshot().player.max_health == 100,
            "Restoring maximum health must preserve current damage.");
}

void player_survives_fifteen_seconds_in_melee_range() {
    ArenaConfig config;
    config.npc.spawn = config.player.spawn;
    Arena arena(config);

    for (Tick elapsed = 0; elapsed < 15 * ticks_per_second; ++elapsed) {
        arena.step();
    }

    const auto player = arena.snapshot().player;
    require(player.max_health == 200 && player.health == 32,
            "A stationary player must survive fifteen seconds of uninterrupted NPC melee.");

    // Also cover fifteen seconds measured from the first impact, after the opening windup.
    for (Tick elapsed = 0; elapsed <= config.npc.melee.windup_ticks; ++elapsed) {
        arena.step();
    }
    require(arena.snapshot().player.health == 24, "The player must still be alive fifteen seconds after the first hit.");
}

void arena_consumes_character_instances() {
    Arena arena(ArenaDescription{
        .attributes = AttributeCatalog({
            {.name = "vitality", .type = AttributeType::integer, .minimum = 1},
            {.name = "hull", .type = AttributeType::integer, .minimum = 1},
            {.name = "stride", .type = AttributeType::integer, .minimum = 0},
            {.name = "strike", .type = AttributeType::decimal, .minimum = FixedPoint{0}},
            {.name = "bite", .type = AttributeType::integer, .minimum = 0},
            {.name = "reach", .type = AttributeType::integer, .minimum = 0},
            {.name = "focus", .type = AttributeType::integer, .minimum = 0},
            {.name = "spore_resistance", .type = AttributeType::integer, .minimum = 0},
        }),
        .player = {
            .actor = {{{"vitality", 120}, {"stride", 90}, {"strike", FixedPoint{14'250}},
                       {"reach", 700}, {"focus", 3}}},
            .max_health_attribute = "vitality", .movement_attribute = "stride",
            .damage_attribute = "strike", .range_attribute = "reach", .current_health = 73,
            .windup_ticks = 0,
        },
        .npc = {
            .actor = {{{"hull", 45}, {"stride", 50}, {"bite", 8}, {"reach", 0}, {"spore_resistance", 60}}},
            .spawn = {700, 0},
            .max_health_attribute = "hull", .movement_attribute = "stride",
            .damage_attribute = "bite", .range_attribute = "reach", .current_health = 31,
        },
        .player_attack_buff = BuffDefinition{
            .type = 1, .modifiers = {{"strike", FixedPoint{6'500}}, {"focus", 2}}, .duration_ticks = 2,
        },
        .npc_behavior = bt::TreeDescription{
            .root = {
                .kind = bt::NodeKind::guard, .task = "can_fight",
                .children = {{.kind = bt::NodeKind::action, .task = "hold_position"}},
            },
            .variables = {{"idle_anchor", bt::ValueType::position, bt::Value{Position{}}}},
        },
        .npc_trace_capacity = 32,
        .npc_initial_variables = {{"idle_anchor", bt::Value{Position{700, 0}}}},
    });

    require(arena.snapshot().player.health == 73 && arena.snapshot().npc.max_health == 45,
            "Arena initialization must consume supplied current health and bound capacity fields.");
    arena.step({.move = {1, 0}, .attack = true, .activate_attack_buff = true});
    require(arena.snapshot().player.position.x == 90 && arena.snapshot().npc.health == 11,
            "Movement and damage must read bound fields with names supplied by actor data.");
    const auto& behavior = arena.npc_behavior();
    const auto* idle_anchor = std::get_if<Position>(behavior.blackboard().get("idle_anchor"));
    require(idle_anchor && *idle_anchor == Position{700, 0},
            "The arena must initialize the NPC's variables from the instance description.");
    require(arena.snapshot().npc.position.x == 700 && !behavior.trace_truncated() &&
                std::ranges::any_of(behavior.trace(), [&](const bt::TraceEvent& event) {
                    return event.kind == bt::TraceKind::enter && behavior.tree().task_name(event.node) == "hold_position";
                }),
            "The arena must execute the configured NPC tree and expose its active task trace.");
    require(arena.attribute(Combatant::player, "strike") == AttributeValue{FixedPoint{20'750}} &&
                arena.snapshot().player.attack_damage == 20,
            "Fractional damage must keep its precision until converting to whole health points.");
    require(arena.attribute(Combatant::player, "focus") == AttributeValue{5} &&
                !arena.attribute(Combatant::npc, "focus") &&
                arena.attribute(Combatant::npc, "spore_resistance") == AttributeValue{60},
            "The arena must preserve optional fields and apply buffs to custom attributes.");
}

void replay_default_fight() {
    Arena first;
    Arena replay;
    for (Tick frame = 0; frame < 4 * ticks_per_second; ++frame) {
        const auto state = first.snapshot();
        const PlayerInput input{
            .move = is_in_range(state.player.position, state.npc.position, state.player.attack_range)
                ? MoveDirection{} : MoveDirection{1, 0},
            .attack = true,
            .activate_attack_buff = frame == 20,
        };

        first.step(input);
        replay.step(input);
        require(first.snapshot() == replay.snapshot(), "Replaying the same inputs must reproduce the same state.");
        require(std::ranges::equal(first.events(), replay.events()), "Replay must preserve combat-event ordering.");
    }

    require(first.snapshot().npc.health == 0 && first.snapshot().player.health > 0,
            "The player should be able to win the default fight through the input API.");
}

void two_players_share_one_enemy() {
    ArenaConfig config;
    config.player.melee.range = 1500;
    config.player.melee.windup_ticks = 0;
    config.npc.spawn = {0, 900};
    config.npc.move_units_per_tick = 0;
    config.npc.max_health = 25;
    Arena arena(config);
    arena.set_player_present(Combatant::second_player, true);
    arena.step_players({
        PlayerInput{.attack = true, .activate_attack_buff = true},
        PlayerInput{.attack = true},
    });

    const auto hit = [&](Combatant source, std::int32_t damage) {
        return std::ranges::any_of(arena.events(), [&](const CombatEvent& event) {
            return event.kind == CombatEventKind::attack_hit && event.source == source &&
                   event.target == Combatant::npc && event.damage == damage;
        });
    };
    require(hit(Combatant::player, 15) && hit(Combatant::second_player, 10),
            "Each player's damage and buff must resolve against the same enemy.");
    require(arena.snapshot().npc.health == 0 && std::ranges::count_if(arena.events(), [](const CombatEvent& event) {
        return event.kind == CombatEventKind::defeated && event.target == Combatant::npc;
    }) == 1, "The shared enemy must be defeated once.");
}

void departing_player_cancels_targeted_windup() {
    ArenaConfig config;
    config.npc.spawn = {0, 850};
    config.npc.move_units_per_tick = 0;
    config.npc.melee.windup_ticks = 3;
    Arena arena(config);
    arena.set_player_present(Combatant::second_player, true);
    arena.step_players({});
    require(arena.snapshot().npc.attack_impact_tick.has_value() &&
                arena.events().front().target == Combatant::second_player,
            "The NPC should pick the closest living player.");

    arena.set_player_present(Combatant::second_player, false);
    require(!arena.fighter(Combatant::second_player) && !arena.snapshot().npc.attack_impact_tick,
            "Removing the target must cancel the pending strike.");
    arena.set_player_present(Combatant::second_player, true);
    for (int i = 0; i < 3; ++i) {
        arena.step_players({});
    }
    require(arena.fighter(Combatant::second_player)->health == config.player.max_health,
            "A newly occupied seat must not inherit the previous occupant's incoming hit.");
}

void authored_collision_clips_movement_and_recovers_blocked_spawn() {
    const ArenaBounds bounds{{-2000, -2000}, {2000, 2000}};
    const std::array blockers{ArenaBounds{{100, -200}, {180, 200}}};
    require(clip_movement({0, 0}, {1500, 0}, &bounds, blockers) == Position{99, 0},
            "A long input step must not tunnel through a thin obstacle.");
    require(clip_movement({0, 0}, {400, 400}, &bounds, blockers) == Position{99, 400},
            "Diagonal movement must slide along an obstacle in the shared axis order.");
    require(clip_movement({0, 0}, {-2500, 0}, &bounds, blockers) == Position{-2000, 0},
            "The room must clip movement at its authored boundary.");

    ArenaConfig config;
    config.bounds = bounds;
    config.blockers.assign(blockers.begin(), blockers.end());
    config.npc.spawn = {-1900, 0};
    config.npc_detection_range = 1;
    config.player.move_units_per_tick = 850;
    Arena arena(config);
    arena.set_player_present(Combatant::player, false);
    arena.spawn_player(Combatant::player, config.player, Position{115, 0});
    require(arena.snapshot().player.position == config.player.spawn, "A legacy save inside an obstacle must return to camp.");
    arena.step({.move = {1, 0}});
    require(arena.snapshot().player.position == Position{99, 0}, "The authoritative room must use the shared collision rule.");
}

void checkpoint_resumes_buffs_and_windup() {
    ArenaConfig config;
    config.npc.spawn = {800, 0};
    config.npc.move_units_per_tick = 20;
    config.attack_buff_duration_ticks = 28;
    Arena original(config);
    original.set_player_present(Combatant::second_player, true);
    original.step({.attack = true, .activate_attack_buff = true});
    const auto checkpoint = original.save_checkpoint();
    require(original.snapshot().player.attack_impact_tick.has_value() && original.snapshot().npc.attack_impact_tick.has_value(),
            "The checkpoint must have both attack windups in flight.");
    const auto custom = original.apply_buff(Combatant::player,
        {.type = 19, .modifiers = {{"attack_damage", 2}}, .duration_ticks = 11, .exclusive_group = 3}, 7);

    Arena restored(config);
    const auto initial = restored.snapshot();
    for (const auto size : {std::size_t{0}, checkpoint.size() - 1}) {
        try {
            restored.restore_checkpoint(std::span(checkpoint).first(size));
            require(false, "A truncated checkpoint should fail.");
        } catch (const std::invalid_argument&) {
            require(restored.snapshot() == initial, "A failed restore should leave the old arena intact.");
        }
    }
    restored.restore_checkpoint(original.save_checkpoint());
    require(original.save_checkpoint() == restored.save_checkpoint(), "All private checkpoint data must round trip.");
    bool applied_hit = false, expired = false;
    for (int i = 0; i < 45; ++i) {
        if (i == 10) {
            require(original.remove_buff(Combatant::player, custom) == restored.remove_buff(Combatant::player, custom),
                    "Restored buffs must retain their handles.");
        }
        const PlayerInput next{.move = {.z = i > 5 && i < 13}, .attack = i % 8 == 0};
        original.step(next);
        restored.step(next);
        require(original.save_checkpoint() == restored.save_checkpoint(), "A restored arena must continue the same simulation.");
        applied_hit = applied_hit || std::ranges::any_of(restored.events(), [](const CombatEvent& event) {
            return event.kind == CombatEventKind::attack_hit && event.source == Combatant::player;
        });
        expired = expired || restored.buffs(Combatant::player).empty();
    }
    require(applied_hit && expired, "Continuation must resolve the pending attack and run through buff expiry.");
}

void expedition_guards_restore_changed_state_without_stepping_the_cold_population() {
    ArenaConfig config;
    config.stream_npcs = true;
    config.npc_detection_range = 2'000;
    const auto guard = npc_combatant(100'000);
    const auto spare = npc_combatant(1);
    const Position spawn{1'400, 0};
    Arena arena(config);
    require(arena.active_npcs().empty() && !arena.fighter(guard), "A streamed map starts without actors.");

    arena.wake_npc(guard, spawn);
    arena.wake_npc(spare, {30'000, 0});
    require(std::ranges::equal(arena.active_npcs(), std::array{spare, guard}), "Guard order follows stable IDs.");
    arena.step();
    require(arena.last_npc_steps() == 2, "Each eligible active NPC should tick exactly once.");
    const auto position = arena.fighter(guard)->position;
    require(position != spawn, "The guard should chase before going dormant.");
    const BuffDefinition timed{.type = 55, .modifiers = {{"attack_damage", 9}}, .duration_ticks = 3};
    const auto handle = arena.apply_buff(guard, timed, 9);
    require(arena.damage_npc(Combatant::player, guard, 7), "Damage must apply to the visible guard.");
    require(arena.sleep_npc(guard) && arena.sleep_npc(spare), "An idle guard can leave the active simulation.");

    for (std::size_t i = 2; i < 256; ++i) {
        const auto visited = npc_combatant(i);
        arena.wake_npc(visited, {40'000, 0});
        require(arena.damage_npc(Combatant::player, visited, 1) && arena.sleep_npc(visited),
                "Visited wounded guards should leave compact state without active entities.");
    }
    for (int i = 0; i < 8; ++i) {
        arena.step();
        require(arena.last_npc_steps() == 0 && arena.active_npcs().empty() && !arena.fighter(guard),
                "A large cold population must not retain live entities or execute NPC logic.");
    }
    arena.wake_npc(guard, spawn);
    require(arena.fighter(guard)->position == position && arena.fighter(guard)->health == config.npc.max_health - 7,
            "Waking must restore the same guard's position and health.");
    require(arena.buffs(guard).empty() && arena.fighter(guard)->attack_damage == config.npc.melee.damage,
            "Timed buffs must expire while the guard is unloaded.");
    require(arena.apply_buff(guard, timed, 9) > handle, "A wake must not reuse the guard's prior buff handles.");
    arena.step();
    require(arena.last_npc_steps() == 1, "Only the reactivated guard should step.");
}

void expedition_guard_profiles_survive_unloading_and_restore() {
    ArenaConfig config;
    config.stream_npcs = true;
    const auto guard = npc_combatant(0);
    const auto fallback = npc_combatant(1);
    const Position spawn{1'400, 0};
    auto profile = config.npc;
    profile.max_health = 120;
    profile.melee.damage = 23;
    profile.melee.range = 1'200;

    Arena original(config);
    original.set_npc_profile(guard, profile);
    original.set_encounter_strength({1, 150, 200});
    original.wake_npc(guard, spawn);
    original.wake_npc(fallback, {3'400, 0});
    require(original.fighter(guard)->max_health == 180 && original.fighter(fallback)->max_health == 75,
            "Encounter scaling must use each spawn's authored attributes.");
    require(original.damage_npc(Combatant::player, guard, 30) && original.sleep_npc(guard),
            "A damaged guard must be able to leave the active area.");

    Arena restored(config);
    restored.set_npc_profile(guard, profile);
    restored.restore_checkpoint(original.save_checkpoint());
    restored.wake_npc(guard, spawn);
    const auto fighter = restored.fighter(guard);
    require(fighter && fighter->health == 150 && fighter->max_health == 180 &&
            fighter->attack_damage == 46 && fighter->attack_range == 1'200,
            "A resumed named spawn must keep its own attributes and live health.");
}

void expedition_guard_windup_and_defeat_survive_the_residency_boundary() {
    ArenaConfig config;
    config.stream_npcs = true;
    config.npc_detection_range = 2'000;
    config.player.melee.windup_ticks = 2;
    config.npc.melee.windup_ticks = 3;
    const auto guard = npc_combatant(300);
    const Position spawn{500, 0};
    Arena arena(config);
    arena.wake_npc(guard, spawn);
    arena.step({.attack = true});
    require(!arena.sleep_npc(guard), "Pending strikes must keep a guard active through its impact tick.");
    arena.step();
    arena.step();
    require(!arena.sleep_npc(guard), "An outgoing strike should keep the guard after the incoming strike resolves.");
    arena.step();
    require(arena.sleep_npc(guard), "The guard should be eligible for sleep when both impacts settle.");
    arena.wake_npc(guard, spawn);
    require(arena.fighter(guard)->attack_ready_tick > arena.tick(), "An absolute cooldown must survive reactivation.");
    require(arena.damage_npc(Combatant::player, guard, config.npc.max_health), "First lethal projectile should apply.");
    require(!arena.damage_npc(Combatant::player, guard, 1), "Subsequent projectile must not defeat the guard again.");
    require(std::ranges::count_if(arena.events(), [](const CombatEvent& event) {
        return event.kind == CombatEventKind::defeated;
    }) == 1, "A lethal projectile should use one standard defeat event.");
    require(arena.sleep_npc(guard), "The defeated guard can unload immediately.");
    arena.step();
    arena.wake_npc(guard, spawn);
    arena.step();
    require(arena.fighter(guard)->health == 0 && arena.last_npc_steps() == 0 && arena.events().empty(),
            "Reactivating a defeated guard must not revive it or generate a second defeat.");
}

void expedition_capacity_sets_the_valid_seats_and_input_count() {
    const auto guard = npc_combatant(1);
    for (const auto capacity : std::array<std::size_t, 4>{1, 8, 16, arena_player_slot_limit}) {
        ArenaConfig config;
        config.player_capacity = capacity;
        config.stream_npcs = true;
        config.player.melee.windup_ticks = 0;
        config.npc.move_units_per_tick = 0;
        config.npc.melee.range = 0;
        Arena arena(config);
        require(arena.player_capacity() == capacity, "The arena must expose its configured player capacity.");
        const auto last = player_combatant(capacity - 1);
        const auto spawn = capacity == 1 ? Position{} : Position{250, 0};
        if (capacity != 1) {
            arena.spawn_player(last, config.player, spawn);
        }
        arena.wake_npc(guard, {400, 0});

        std::vector<PlayerInput> inputs(capacity);
        inputs.back() = {.move = {1, 0}, .attack = true};
        arena.step_inputs(inputs);
        require(arena.fighter(last)->position == Position{spawn.x + config.player.move_units_per_tick, 0},
                "The final configured seat must receive its own movement input.");
        require(arena.fighter(guard)->health == config.npc.max_health - config.player.melee.damage &&
                    std::ranges::any_of(arena.events(), [&](const CombatEvent& event) {
                        return event.kind == CombatEventKind::attack_hit && event.source == last && event.target == guard;
                    }),
                "The final configured seat must battle the same authored NPC ID at every capacity.");

        try {
            arena.step_inputs(std::span(inputs).first(capacity - 1));
            require(false, "The input buffer must describe every configured seat.");
        } catch (const std::invalid_argument&) {
            require(arena.tick() == 1, "An invalid command count must leave the current tick unchanged.");
        }
        arena.step();
        require(arena.fighter(last)->position == Position{spawn.x + config.player.move_units_per_tick, 0},
                "A primary-player step must clear other seats' previous inputs.");
        if (capacity < arena_player_slot_limit) {
            require(!arena.fighter(player_combatant(capacity)), "A seat beyond the configuration must be absent.");
        }
    }
}

void expedition_accepts_live_collision_tiles() {
    ArenaConfig config;
    config.stream_npcs = true;
    config.player.move_units_per_tick = 450;
    Arena arena(config);
    std::vector<ArenaBounds> warm_blocks{{{100, -50}, {210, 50}}};
    for (std::int32_t i = 0; i < 2'000; ++i) {
        const auto x = 1'000 + 100 * i;
        warm_blocks.push_back({{x, -10}, {x + 10, 10}});
    }
    arena.set_collision_blocks(warm_blocks, 100);
    arena.step({.move = {1, 0}});
    require(arena.snapshot().player.position == Position{99, 0}, "The supplied collision tile must stop authoritative movement.");
    require(arena.last_movement_blockers_tested() == 1,
            "One mover must test only its cells and deduplicate the blocker spanning two cells.");
    arena.step();
    require(arena.last_movement_blockers_tested() == 0, "An idle fighter must not query movement blockers.");
    arena.set_collision_blocks({});
    arena.step({.move = {1, 0}});
    require(arena.snapshot().player.position == Position{549, 0}, "After a tile is released, the streamed collider is gone.");

    ArenaConfig negative = config;
    negative.player.spawn = {-240, -10};
    Arena west(negative);
    const std::array barrier{ArenaBounds{{-100, -18}, {-90, -2}}};
    west.set_collision_blocks(barrier, 100);
    west.step({.move = {1, 0}});
    require(west.snapshot().player.position == Position{-101, -10},
            "Negative-coordinate cells and their exact border must retain the same movement clipping.");
}

void expedition_checkpoint_continues_streamed_combat_and_collision() {
    ArenaConfig config;
    config.stream_npcs = true;
    config.player_capacity = 4;
    config.player.move_units_per_tick = 450;
    config.player.melee.windup_ticks = 10;
    config.npc_detection_range = 2'000;
    config.npc.melee.windup_ticks = 12;
    const auto near = npc_combatant(100'000);
    const auto cold = npc_combatant(50'000);
    const auto dead = npc_combatant(600);
    const auto fresh = npc_combatant(300);
    const auto relocated = npc_combatant(301);
    const Position cold_spawn{40'000, 100};
    const Position old_wake_point{1'400, 300};
    const std::array blocks{ArenaBounds{{100, -50}, {210, 50}}};
    const std::array restored_blocks{blocks[0], ArenaBounds{{1'390, 290}, {1'410, 310}}};
    Arena original(config);
    original.set_collision_blocks(blocks, 100);
    original.set_player_present(player_combatant(3), true);
    original.wake_npc(near, {60, 450});
    original.wake_npc(cold, cold_spawn);
    original.wake_npc(dead, {10'000, 0});
    original.wake_npc(relocated, old_wake_point);
    original.step({.attack = true, .activate_attack_buff = true});
    require(original.fighter(near)->attack_impact_tick.has_value() &&
            original.fighter(Combatant::player)->attack_impact_tick.has_value(),
            "A streamed image must include active windups in both directions.");
    require(original.damage_npc(Combatant::player, dead, config.npc.max_health), "The dead guard must stay resident.");
    require(original.damage_npc(Combatant::player, cold, 7), "The cold guard must retain its wound.");
    const BuffDefinition timed{.type = 53, .modifiers = {{"attack_damage", 3}}, .duration_ticks = 2};
    const auto old_handle = original.apply_buff(cold, timed, 42);
    require(original.sleep_npc(cold), "The wounded guard must go dormant.");
    for (int i = 0; i < 4; ++i) original.step();
    original.wake_npc(fresh, {25'000, 0});
    require(original.damage_npc(Combatant::player, near, 1), "The checkpoint must include a wide ID in completed events.");
    require(original.fighter(relocated)->position != old_wake_point, "The relocated guard must have left its wake point.");
    original.set_collision_blocks(restored_blocks, 100);
    const auto image = original.save_checkpoint();

    Arena restored(config);
    restored.set_collision_blocks(restored_blocks, 100);
    try {
        restored.restore_checkpoint(std::span(image).first(image.size() - 1));
        require(false, "A truncated streamed image should fail.");
    } catch (const std::invalid_argument&) {
        require(restored.active_npcs().empty() && restored.tick() == 0,
                "A failed streamed restore must retain the original arena.");
    }
    restored.restore_checkpoint(image);
    require(std::ranges::equal(restored.active_npcs(), std::array{fresh, relocated, dead, near}) &&
            restored.fighter(dead)->health == 0 && !restored.fighter(cold) &&
            std::ranges::equal(original.events(), restored.events()) &&
            restored.save_checkpoint() == image, "The streamed image must round trip exactly.");

    for (auto* arena : {&original, &restored}) {
        arena->wake_npc(cold, cold_spawn);
        require(arena->fighter(cold)->health == config.npc.max_health - 7 && arena->buffs(cold).empty(),
                "A restored dormant guard must preserve health and expire buffs on wake.");
        require(arena->apply_buff(cold, timed, 42) > old_handle, "Dormant buffs must preserve future handle allocation.");
    }
    bool resolved = false;
    for (int i = 0; i < 15; ++i) {
        const PlayerInput input{.move = {1, 0}};
        original.step(input);
        restored.step(input);
        require(original.save_checkpoint() == restored.save_checkpoint(), "The restored streamed fight diverged.");
        if (i == 0) {
            require(restored.fighter(Combatant::player)->position == Position{99, 0},
                    "The hosted collision working set must remain installed on restore.");
        }
        resolved |= std::ranges::any_of(restored.events(), [&](const CombatEvent& event) {
            return event.kind == CombatEventKind::attack_hit && event.target == near;
        });
    }
    require(resolved, "The attack pending in the checkpoint must resolve after restore.");
}

void expedition_checkpoint_keeps_a_large_changed_cold_population() {
    ArenaConfig config;
    config.stream_npcs = true;
    Arena original(config);
    constexpr std::size_t cold_count = 12'000;
    const Position spawn{40'000, 0};
    for (std::size_t i = 0; i < cold_count; ++i) {
        const auto guard = npc_combatant(i + 1);
        original.wake_npc(guard, spawn);
        require(original.damage_npc(Combatant::player, guard, 1) && original.sleep_npc(guard),
                "Each visited guard should leave a compact record.");
    }
    original.step();
    const auto image = original.save_checkpoint();
    require(image.size() > 256 * 1024, "The streamed image should exceed the compact static arena budget.");
    Arena restored(config);
    restored.restore_checkpoint(image);
    require(restored.active_npcs().empty() && restored.save_checkpoint() == image,
            "A large checkpoint must restore dormant data without materializing fighters.");
    restored.wake_npc(npc_combatant(cold_count), spawn);
    require(restored.fighter(npc_combatant(cold_count))->health == config.npc.max_health - 1,
            "The final dormant record must preserve its wound.");
}

void melee_is_occluded_and_guard_routes_around_a_local_wall() {
    ArenaConfig config;
    config.player.spawn = {-120, 0};
    config.npc.spawn = {120, 0};
    config.npc.move_units_per_tick = 20;
    config.player.melee = {.damage = 7, .range = 500, .windup_ticks = 0, .cooldown_ticks = 1};
    config.npc.melee = {.damage = 7, .range = 500, .windup_ticks = 0, .cooldown_ticks = 1};
    config.bounds = ArenaBounds{{-400, -400}, {400, 400}};
    config.blockers = {ArenaBounds{{-10, -60}, {10, 60}}};
    Arena arena(config);
    const MeleeAim rewind{Combatant::npc, config.player.spawn, config.npc.spawn};
    arena.step(PlayerInput{.attack = true, .historical_aim = rewind});
    require(arena.events().empty() && arena.snapshot().npc.health == config.npc.max_health &&
            arena.snapshot().player.health == config.player.max_health,
            "The wall must block both historical player aim and guard melee.");
    for (int i = 0; i != 12 && arena.snapshot().player.health == config.player.max_health; ++i) {
        arena.step();
    }
    require(arena.snapshot().player.health < config.player.max_health,
            "A guard should navigate around the wall and eventually land a visible strike.");
}

void safe_zones_keep_guards_out_and_allow_player_recovery() {
    ArenaConfig config;
    config.player.spawn = {200, 0};
    config.npc.spawn = {-200, 0};
    config.npc.move_units_per_tick = 600;
    config.npc.melee.range = 0;
    const std::array zones{ArenaSafeZone{{0, 0}, 50}};
    Arena arena(config);
    arena.set_safe_zones(zones);
    arena.step();
    require(arena.snapshot().npc.position == config.npc.spawn,
            "A guard must not cross a safe circle even if it can traverse it in one step.");

    arena.restore_player_passage(Combatant::player, 0, 12);
    require(arena.recover_player(Combatant::player, 30) == 30,
            "Recovery must bring a defeated fighter back without moving them.");
    require(arena.recover_player(Combatant::player, 1'000) == config.player.max_health &&
            arena.snapshot().player.position == config.player.spawn &&
            arena.snapshot().player.attack_ready_tick == 13,
            "Recovery must stop at maximum health and preserve the existing skill cooldown.");

    Arena restored(config);
    restored.set_safe_zones(zones);
    restored.restore_checkpoint(arena.save_checkpoint());
    restored.step();
    require(restored.snapshot().npc.position == config.npc.spawn,
            "An arena restored with the same map must keep its safe zones.");
}

} // namespace

int main() {
    movement_and_range();
    npc_chase_and_dodge();
    player_attack_cooldown_and_buff();
    same_tick_ko();
    stats_drive_movement_reach_and_health();
    arena_consumes_character_instances();
    replay_default_fight();
    two_players_share_one_enemy();
    departing_player_cancels_targeted_windup();
    authored_collision_clips_movement_and_recovers_blocked_spawn();
    checkpoint_resumes_buffs_and_windup();
    expedition_guards_restore_changed_state_without_stepping_the_cold_population();
    expedition_guard_profiles_survive_unloading_and_restore();
    expedition_guard_windup_and_defeat_survive_the_residency_boundary();
    expedition_capacity_sets_the_valid_seats_and_input_count();
    expedition_accepts_live_collision_tiles();
    expedition_checkpoint_continues_streamed_combat_and_collision();
    expedition_checkpoint_keeps_a_large_changed_cold_population();
    melee_is_occluded_and_guard_routes_around_a_local_wall();
    safe_zones_keep_guards_out_and_allow_player_recovery();
    player_survives_fifteen_seconds_in_melee_range();
    std::cout << "Astra arena checks passed.\n";
}
