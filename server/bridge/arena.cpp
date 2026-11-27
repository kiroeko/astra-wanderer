#include "astra_native.h"

#include <astra/sim/arena.hpp>

#include <variant>

using namespace astra::sim;

static_assert(sizeof(AstraFighterView) == 40);
static_assert(sizeof(AstraArenaFrame) == 216);

namespace {

AstraFighterView view(const Arena& arena, Combatant target, const FighterSnapshot& fighter) {
    const auto speed = arena.attribute(target, "move_units_per_tick");
    return {
        .x = fighter.position.x,
        .z = fighter.position.z,
        .move_units_per_tick = fighter.health > 0 && speed ? std::get<std::int32_t>(*speed) : 0,
        .health = fighter.health,
        .max_health = fighter.max_health,
        .impact_tick = fighter.attack_impact_tick.value_or(0),
        .ready_tick = fighter.attack_ready_tick,
    };
}

uint32_t id(Combatant target) {
    return target == Combatant::player ? 0U : 1U;
}

int32_t copy_frame(const Arena& arena, AstraArenaFrame& frame, uint32_t applied) {
    const auto state = arena.snapshot();
    const auto events = arena.events();
    if (events.size() > std::size(frame.events)) {
        return -1;
    }
    frame = {};
    frame.player = view(arena, Combatant::player, state.player);
    frame.npc = view(arena, Combatant::npc, state.npc);
    for (const auto& event : events) {
        const auto kind = static_cast<uint32_t>(event.kind) + 1;
        frame.events[frame.event_count++] = {kind, id(event.source), id(event.target), event.damage};
        if (event.kind == CombatEventKind::attack_started && event.source == Combatant::player) {
            applied |= 1U;
        }
    }
    return static_cast<int32_t>(applied);
}

} // namespace

uint32_t astra_abi_version() {
    return 1;
}

void* astra_arena_create() {
    try {
        return new Arena;
    } catch (...) {
        return nullptr;
    }
}

void astra_arena_destroy(void* handle) {
    delete static_cast<Arena*>(handle);
}

int32_t astra_arena_state(void* handle, AstraArenaFrame* frame) {
    if (!handle || !frame) {
        return -1;
    }
    try {
        return copy_frame(*static_cast<Arena*>(handle), *frame, 0);
    } catch (...) {
        return -1;
    }
}

int32_t astra_arena_step(void* handle, int32_t x, int32_t z, uint32_t actions,
                        AstraArenaFrame* frame) {
    if (!handle || !frame) {
        return -1;
    }
    try {
        auto& arena = *static_cast<Arena*>(handle);
        const auto applied_buff = (actions & 2U) && arena.snapshot().player.health > 0;
        arena.step({{x, z}, (actions & 1U) != 0, applied_buff});
        return copy_frame(arena, *frame, applied_buff ? 2U : 0U);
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
