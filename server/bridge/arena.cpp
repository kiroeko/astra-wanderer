#include "astra_native.h"

#include <astra/sim/arena.hpp>

#include <variant>

using namespace astra::sim;

static_assert(sizeof(AstraFighterView) == 40);
static_assert(sizeof(AstraPlayerCommand) == 12);
static_assert(sizeof(AstraPlayerProfile) == 28);
static_assert(sizeof(AstraArenaFrame) == 328);

namespace {

constexpr std::array seats{Combatant::player, Combatant::second_player};

AstraFighterView view(const Arena& arena, Combatant target) {
    const auto fighter = arena.fighter(target);
    if (!fighter) {
        return {};
    }
    const auto speed = arena.attribute(target, "move_units_per_tick");
    return {
        .x = fighter->position.x,
        .z = fighter->position.z,
        .move_units_per_tick = fighter->health > 0 && speed ? std::get<std::int32_t>(*speed) : 0,
        .health = fighter->health,
        .max_health = fighter->max_health,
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
        const auto kind = static_cast<uint32_t>(event.kind) + 1;
        frame.events[frame.event_count++] = {
            kind, static_cast<uint32_t>(event.source), static_cast<uint32_t>(event.target), event.damage,
        };
        if (event.kind == CombatEventKind::attack_started && event.source != Combatant::npc) {
            frame.applied[event.source == Combatant::player ? 0 : 1] |= 1U;
        }
    }
    return 0;
}

} // namespace

uint32_t astra_abi_version() {
    return 1;
}

void* astra_arena_create() {
    try {
        auto arena = std::make_unique<Arena>();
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
        auto config = ArenaConfig{}.player;
        const auto fields = profile->fields;
        if (fields & ASTRA_PROFILE_MAX_HEALTH) {
            config.max_health = profile->max_health;
        }
        if (fields & ASTRA_PROFILE_SPEED) {
            config.move_units_per_tick = profile->move_units_per_tick;
        }
        if (fields & ASTRA_PROFILE_DAMAGE) {
            config.melee.damage = profile->attack_damage;
        }
        if (fields & ASTRA_PROFILE_RANGE) {
            config.melee.range = profile->attack_range;
        }
        std::optional<Position> position;
        if (fields & ASTRA_PROFILE_POSITION) {
            position = Position{profile->x, profile->z};
        }
        static_cast<Arena*>(handle)->spawn_player(seats[seat], config, position);
        return 0;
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
