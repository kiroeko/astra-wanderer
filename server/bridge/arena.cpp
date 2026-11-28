#include "astra_native.h"

#include <astra/sim/arena.hpp>

#include <algorithm>
#include <variant>

using namespace astra::sim;

static_assert(sizeof(AstraFighterView) == 40);
static_assert(sizeof(AstraPlayerCommand) == 12);
static_assert(sizeof(AstraPlayerProfile) == 28);
static_assert(sizeof(AstraArenaFrame) == 328);
static_assert(sizeof(AstraExpeditionCommand) == 32);
static_assert(sizeof(AstraExpeditionFrame) == 1864);
static_assert(ASTRA_EXPEDITION_PLAYERS == arena_max_players && ASTRA_EXPEDITION_NPCS == arena_max_npcs);

namespace {

constexpr std::array seats{Combatant::player, Combatant::second_player};
constexpr uint32_t max_map_blockers = 32;

Position decode_point(AstraMapPoint point) {
    return {point.x, point.z};
}

ArenaBounds decode_rect(AstraMapRect rect) {
    return {decode_point(rect.min), decode_point(rect.max)};
}

bool valid_rect(const ArenaBounds& rect) {
    return rect.minimum.x < rect.maximum.x && rect.minimum.z < rect.maximum.z;
}

void spawn(Arena& arena, Combatant seat, const AstraPlayerProfile& profile) {
    auto config = ArenaConfig{}.player;
    config.spawn = arena.camp();
    const auto fields = profile.fields;
    if (fields & ASTRA_PROFILE_MAX_HEALTH) {
        config.max_health = profile.max_health;
    }
    if (fields & ASTRA_PROFILE_SPEED) {
        config.move_units_per_tick = profile.move_units_per_tick;
    }
    if (fields & ASTRA_PROFILE_DAMAGE) {
        config.melee.damage = profile.attack_damage;
    }
    if (fields & ASTRA_PROFILE_RANGE) {
        config.melee.range = profile.attack_range;
    }
    std::optional<Position> position;
    if (fields & ASTRA_PROFILE_POSITION) {
        position = Position{profile.x, profile.z};
    }
    arena.spawn_player(seat, config, position);
}

AstraCombatEvent encode_event(const CombatEvent& event) {
    return {static_cast<uint32_t>(event.kind) + 1, static_cast<uint32_t>(event.source),
            static_cast<uint32_t>(event.target), event.damage};
}

AstraFighterView view(const Arena& arena, Combatant target) {
    const auto fighter = arena.fighter(target);
    if (!fighter) {
        return {};
    }
    const auto speed = arena.attribute(target, "move_units_per_tick");
    uint32_t attack_buff_ticks_left = 0;
    for (const auto& buff : arena.buffs(target)) {
        if (buff.effective && buff.definition.type == arena_attack_buff_type && buff.expires_at) {
            // Timed buffs use uint32_t durations; keep a stacked effect visible until its last expiry.
            attack_buff_ticks_left = std::max(attack_buff_ticks_left,
                static_cast<uint32_t>(*buff.expires_at - arena.tick()));
        }
    }
    return {
        .x = fighter->position.x,
        .z = fighter->position.z,
        .move_units_per_tick = fighter->health > 0 && speed ? std::get<std::int32_t>(*speed) : 0,
        .health = fighter->health,
        .max_health = fighter->max_health,
        .attack_buff_ticks_left = attack_buff_ticks_left,
        .impact_tick = fighter->attack_impact_tick.value_or(0),
        .ready_tick = fighter->attack_ready_tick,
    };
}

int32_t copy_frame(const Arena& arena, AstraArenaFrame& frame, std::array<uint32_t, 2> applied = {}) {
    const auto events = arena.events();
    if (events.size() > std::size(frame.events)) {
        return -1;
    }
    frame = {};
    for (std::size_t i = 0; i < seats.size(); ++i) {
        frame.players[i] = view(arena, seats[i]);
        frame.applied[i] = applied[i];
    }
    frame.npc = view(arena, Combatant::npc);
    for (const auto& event : events) {
        frame.events[frame.event_count++] = encode_event(event);
        if (event.kind == CombatEventKind::attack_started && event.source != Combatant::npc) {
            frame.applied[event.source == Combatant::player ? 0 : 1] |= 1U;
        }
    }
    return 0;
}

int32_t copy_frame(const Arena& arena, AstraExpeditionFrame& frame,
                   std::array<uint32_t, ASTRA_EXPEDITION_PLAYERS> applied = {}) {
    const auto events = arena.events();
    if (events.size() > std::size(frame.events)) {
        return -1;
    }
    frame = {};
    for (std::size_t i = 0; i < std::size(frame.players); ++i) {
        frame.players[i] = view(arena, player_combatant(i));
        frame.applied[i] = applied[i];
    }
    for (std::size_t i = 0; i < std::size(frame.npcs); ++i) {
        frame.npcs[i] = view(arena, npc_combatant(i));
    }
    for (const auto& event : events) {
        frame.events[frame.event_count++] = encode_event(event);
        const auto source = static_cast<std::size_t>(event.source);
        if (event.kind == CombatEventKind::attack_started && source != 1 && source <= ASTRA_EXPEDITION_PLAYERS) {
            frame.applied[source == 0 ? 0 : source - 1] |= 1U;
        }
    }
    return 0;
}

} // namespace

uint32_t astra_abi_version() {
    return 1;
}

uint32_t astra_arena_attack_buff_type() {
    return arena_attack_buff_type;
}

void* astra_arena_create() {
    return astra_arena_create_at_rate(ticks_per_second);
}

void* astra_arena_create_at_rate(uint32_t rate) {
    try {
        auto arena = std::make_unique<Arena>(ArenaConfig{}, rate);
        arena->set_player_present(Combatant::player, false);
        return arena.release();
    } catch (...) {
        return nullptr;
    }
}

void astra_arena_destroy(void* handle) {
    delete static_cast<Arena*>(handle);
}

int32_t astra_arena_set_player(void* handle, uint32_t seat, uint32_t present) {
    if (!handle || seat >= seats.size()) {
        return -1;
    }
    try {
        static_cast<Arena*>(handle)->set_player_present(seats[seat], present != 0);
        return 0;
    } catch (...) {
        return -1;
    }
}

int32_t astra_arena_spawn_player(void* handle, uint32_t seat, const AstraPlayerProfile* profile) {
    if (!handle || !profile || seat >= seats.size()) {
        return -1;
    }
    try {
        spawn(*static_cast<Arena*>(handle), seats[seat], *profile);
        return 0;
    } catch (...) {
        return -1;
    }
}

void* astra_expedition_create() {
    return astra_expedition_create_at_rate(ticks_per_second);
}

void* astra_expedition_create_at_rate(uint32_t rate) {
    try {
        ArenaConfig config;
        config.player_capacity = ASTRA_EXPEDITION_PLAYERS;
        config.bounds = ArenaBounds{{-36'000, -22'000}, {36'000, 22'000}};
        config.npc_detection_range = 5'200;
        constexpr std::array spawns{
            Position{7'000, 4'000}, Position{13'000, -4'500}, Position{16'000, 6'000},
            Position{24'500, 0}, Position{28'000, 11'000}, Position{33'000, -13'000},
            Position{-9'000, 3'000}, Position{-14'800, -7'300}, Position{-21'000, 8'500},
            Position{-29'000, 5'000}, Position{-32'000, -15'000},
        };
        for (const auto position : spawns) {
            auto npc = config.npc;
            npc.spawn = position;
            config.additional_npcs.push_back(npc);
        }
        auto arena = std::make_unique<Arena>(config, rate);
        arena->set_player_present(Combatant::player, false);
        return arena.release();
    } catch (...) {
        return nullptr;
    }
}

void* astra_expedition_create_map(const AstraMapRect* bounds, const AstraMapPoint* camp, int32_t detection_range,
                                 const AstraMapRect* blockers, uint32_t blocker_count,
                                 const AstraMapPoint* guards, uint32_t guard_count) {
    return astra_expedition_create_map_at_rate(bounds, camp, detection_range, blockers, blocker_count, guards, guard_count, ticks_per_second);
}

void* astra_expedition_create_map_at_rate(const AstraMapRect* bounds, const AstraMapPoint* camp, int32_t detection_range,
                                 const AstraMapRect* blockers, uint32_t blocker_count,
                                 const AstraMapPoint* guards, uint32_t guard_count, uint32_t rate) {
    if (!bounds || !camp || detection_range <= 0 || !guards || guard_count == 0 ||
        guard_count > ASTRA_EXPEDITION_NPCS || blocker_count > max_map_blockers || (blocker_count && !blockers)) {
        return nullptr;
    }
    try {
        ArenaConfig config;
        config.player_capacity = ASTRA_EXPEDITION_PLAYERS;
        config.bounds = decode_rect(*bounds);
        config.player.spawn = decode_point(*camp);
        config.npc_detection_range = detection_range;
        config.npc.spawn = decode_point(guards[0]);
        for (uint32_t i = 1; i < guard_count; ++i) {
            auto npc = config.npc;
            npc.spawn = decode_point(guards[i]);
            config.additional_npcs.push_back(npc);
        }
        for (uint32_t i = 0; i < blocker_count; ++i) {
            const auto rect = decode_rect(blockers[i]);
            if (!valid_rect(rect)) {
                return nullptr;
            }
            config.blockers.push_back(rect);
        }
        auto arena = std::make_unique<Arena>(config, rate);
        arena->set_player_present(Combatant::player, false);
        return arena.release();
    } catch (...) {
        return nullptr;
    }
}

int32_t astra_step_map_move(int32_t x, int32_t z, int32_t dx, int32_t dz, int32_t speed,
                            const AstraMapRect* bounds, const AstraMapRect* blockers, uint32_t blocker_count,
                            int32_t* next_x, int32_t* next_z) {
    if (!bounds || !next_x || !next_z || blocker_count > max_map_blockers || (blocker_count && !blockers)) {
        return -1;
    }
    const auto limit = decode_rect(*bounds);
    if (!valid_rect(limit)) {
        return -1;
    }
    std::array<ArenaBounds, max_map_blockers> obstacles{};
    for (uint32_t i = 0; i < blocker_count; ++i) {
        obstacles[i] = decode_rect(blockers[i]);
    }
    const Position from{x, z};
    const auto point = clip_movement(from, step_move(from, {dx, dz}, speed), &limit,
        std::span{obstacles.data(), blocker_count});
    *next_x = point.x;
    *next_z = point.z;
    return 0;
}

int32_t astra_expedition_set_player(void* handle, uint32_t seat, const AstraPlayerProfile* profile) {
    if (!handle || seat >= ASTRA_EXPEDITION_PLAYERS) {
        return -1;
    }
    try {
        auto& arena = *static_cast<Arena*>(handle);
        if (profile) {
            spawn(arena, player_combatant(seat), *profile);
        } else {
            arena.set_player_present(player_combatant(seat), false);
        }
        return 0;
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_state(void* handle, AstraExpeditionFrame* frame) {
    if (!handle || !frame) {
        return -1;
    }
    try {
        return copy_frame(*static_cast<Arena*>(handle), *frame);
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_step(void* handle, const AstraExpeditionCommand* commands, AstraExpeditionFrame* frame) {
    if (!handle || !commands || !frame) {
        return -1;
    }
    try {
        auto& arena = *static_cast<Arena*>(handle);
        std::array<PlayerInput, ASTRA_EXPEDITION_PLAYERS> inputs{};
        std::array<uint32_t, ASTRA_EXPEDITION_PLAYERS> applied{};
        for (std::size_t i = 0; i < inputs.size(); ++i) {
            const auto& command = commands[i];
            const auto fighter = arena.fighter(player_combatant(i));
            const bool buff = (command.input.actions & 2U) && fighter && fighter->health > 0;
            auto& input = inputs[i];
            input = {{command.input.x, command.input.z}, (command.input.actions & 1U) != 0, buff};
            if (command.target != 0) {
                if (command.target >= ASTRA_EXPEDITION_PLAYERS + ASTRA_EXPEDITION_NPCS) {
                    return -1;
                }
                input.historical_aim = MeleeAim{static_cast<Combatant>(command.target),
                    {command.player_view_x, command.player_view_z}, {command.target_view_x, command.target_view_z}};
            }
            applied[i] = buff ? 2U : 0U;
        }
        arena.step_inputs(inputs);
        return copy_frame(arena, *frame, applied);
    } catch (...) {
        return -1;
    }
}

int32_t astra_arena_state(void* handle, AstraArenaFrame* frame) {
    if (!handle || !frame) {
        return -1;
    }
    try {
        return copy_frame(*static_cast<Arena*>(handle), *frame);
    } catch (...) {
        return -1;
    }
}

int32_t astra_arena_step_players(void* handle, const AstraPlayerCommand* commands,
                                AstraArenaFrame* frame) {
    if (!handle || !commands || !frame) {
        return -1;
    }
    try {
        auto& arena = *static_cast<Arena*>(handle);
        std::array<PlayerInput, 2> inputs{};
        std::array<uint32_t, 2> applied{};
        for (std::size_t i = 0; i < seats.size(); ++i) {
            const auto& input = commands[i];
            const auto fighter = arena.fighter(seats[i]);
            const bool buff = (input.actions & 2U) && fighter && fighter->health > 0;
            inputs[i] = {{input.x, input.z}, (input.actions & 1U) != 0, buff};
            applied[i] = buff ? 2U : 0U;
        }
        arena.step_players(inputs);
        return copy_frame(arena, *frame, applied);
    } catch (...) {
        return -1;
    }
}

uint32_t astra_sim_tick_rate() {
    return ticks_per_second;
}

void astra_step_move(int32_t x, int32_t z, int32_t dx, int32_t dz, int32_t speed,
                     int32_t* next_x, int32_t* next_z) {
    const auto next = step_move({x, z}, {dx, dz}, speed);
    *next_x = next.x;
    *next_z = next.z;
}
