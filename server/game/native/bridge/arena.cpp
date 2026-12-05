#include "astra_sim_bridge.h"

#include <astra/sim/arena.hpp>

#include <algorithm>
#include <stdexcept>
#include <variant>

using namespace astra::sim;

static_assert(sizeof(AstraFighterView) == 56);
static_assert(sizeof(AstraPlayerCommand) == 12);
static_assert(sizeof(AstraPlayerProfile) == 28);
static_assert(sizeof(AstraArenaFrame) == 376);
static_assert(sizeof(AstraExpeditionCommand) == 44);
static_assert(sizeof(AstraExpeditionFrame) == 12);
static_assert(sizeof(AstraExpeditionNPC) == 64);
static_assert(sizeof(AstraSafeZone) == 12);
static_assert(sizeof(AstraAttributeName) == 32);
static_assert(sizeof(AstraAttributeValue) == 1036);

namespace {

constexpr std::array seats{Combatant::player, Combatant::second_player};
constexpr uint32_t stack_map_blockers = 32;

Position decode_point(AstraMapPoint point) {
    return {point.x, point.z};
}

ArenaBounds decode_rect(AstraMapRect rect) {
    return {decode_point(rect.min), decode_point(rect.max)};
}

bool valid_rect(const ArenaBounds& rect) {
    return rect.minimum.x < rect.maximum.x && rect.minimum.z < rect.maximum.z;
}

void apply_attributes(FighterConfig& config, const AstraPlayerProfile& profile) {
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
}

void spawn(Arena& arena, Combatant seat, const AstraPlayerProfile& profile) {
    auto config = ArenaConfig{}.player;
    config.spawn = arena.camp();
    apply_attributes(config, profile);
    std::optional<Position> position;
    if (profile.fields & ASTRA_PROFILE_POSITION) {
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
        .attack_damage = fighter->attack_damage,
        .attack_range = fighter->attack_range,
        .attack_windup_ticks = fighter->attack_windup_ticks,
        .focus_target_plus_one = fighter->focus_target ? static_cast<uint32_t>(*fighter->focus_target) + 1 : 0,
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

int32_t copy_frame(const Arena& arena, AstraExpeditionFrame& frame, std::span<AstraFighterView> players,
                   std::span<uint32_t> applied, std::span<AstraExpeditionNPC> npcs,
                   std::span<AstraCombatEvent> output) {
    const auto events = arena.events();
    const auto active = arena.active_npcs();
    if (events.size() > output.size() || active.size() > npcs.size()) {
        return -1;
    }
    frame = {};
    for (std::size_t i = 0; i < players.size(); ++i) {
        players[i] = view(arena, player_combatant(i));
    }
    frame.npc_count = static_cast<uint32_t>(active.size());
    frame.npc_steps = static_cast<uint32_t>(arena.last_npc_steps());
    for (std::size_t i = 0; i < active.size(); ++i) {
        npcs[i] = {static_cast<uint32_t>(active[i]), arena.encounter_level(active[i]), view(arena, active[i])};
    }
    for (const auto& event : events) {
        output[frame.event_count++] = encode_event(event);
        const auto source = static_cast<std::size_t>(event.source);
        if (event.kind == CombatEventKind::attack_started && source != 1 && source <= players.size()) {
            applied[source == 0 ? 0 : source - 1] |= 1U;
        }
    }
    return 0;
}

} // namespace

uint32_t astra_sim_abi_version() {
    return 9;
}

uint32_t astra_arena_attack_buff_type() {
    return arena_attack_buff_type;
}

int32_t astra_combat_read_attributes(void* handle, uint32_t seat, const AstraAttributeName* names,
                                     AstraAttributeValue* values, uint32_t count) {
    if (!handle || !names || !values || count == 0 || count > 64) return -1;
    const auto& arena = *static_cast<const Arena*>(handle);
    if (seat >= arena.player_capacity()) return -1;
    try {
        const auto actor = player_combatant(seat);
        if (!arena.fighter(actor)) return -1;
        for (uint32_t i = 0; i < count; ++i) {
            auto& output = values[i];
            output.kind = ASTRA_ATTRIBUTE_ABSENT;
            output.value = 0;
            output.length = 0;
            const auto& name = names[i].bytes;
            const auto length = std::find(std::begin(name), std::end(name), 0) - std::begin(name);
            const auto value = arena.attribute(actor, {reinterpret_cast<const char*>(name), static_cast<std::size_t>(length)});
            if (!value) continue;
            if (const auto* flag = std::get_if<bool>(&*value)) {
                output.kind = ASTRA_ATTRIBUTE_BOOL;
                output.value = *flag ? 1 : 0;
            } else if (const auto* integer = std::get_if<std::int32_t>(&*value)) {
                output.kind = ASTRA_ATTRIBUTE_INTEGER;
                output.value = *integer;
            } else if (const auto* decimal = std::get_if<FixedPoint>(&*value)) {
                output.kind = ASTRA_ATTRIBUTE_DECIMAL;
                output.value = decimal->raw;
            } else if (const auto* text = std::get_if<std::string>(&*value)) {
                if (text->size() > std::size(output.text)) return -1;
                output.kind = ASTRA_ATTRIBUTE_STRING;
                output.length = static_cast<uint32_t>(text->size());
                std::ranges::copy(*text, output.text);
            }
        }
        return 0;
    } catch (...) {
        return -1;
    }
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

int32_t astra_combat_save(void* handle, uint8_t* data, uint32_t capacity) {
    if (!handle) return -1;
    try {
        const auto bytes = static_cast<Arena*>(handle)->save_checkpoint();
        if (data) {
            if (capacity < bytes.size()) return -2;
            std::ranges::copy(bytes, data);
        }
        return static_cast<int32_t>(bytes.size());
    } catch (const std::length_error&) {
        return -2;
    } catch (...) {
        return -1;
    }
}

int32_t astra_combat_restore(void* handle, const uint8_t* data, uint32_t length) {
    if (!handle || !data) return -1;
    try {
        static_cast<Arena*>(handle)->restore_checkpoint({data, length});
        return 0;
    } catch (...) {
        return -1;
    }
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

void* astra_expedition_create(const AstraMapRect* bounds, const AstraMapPoint* camp, int32_t detection_range,
                             uint32_t rate, uint32_t player_count) {
    if (!bounds || !camp || detection_range <= 0 || !valid_rect(decode_rect(*bounds))) {
        return nullptr;
    }
    try {
        ArenaConfig config;
        config.player_capacity = player_count;
        config.bounds = decode_rect(*bounds);
        config.player.spawn = decode_point(*camp);
        config.npc_detection_range = detection_range;
        config.stream_npcs = true;
        auto arena = std::make_unique<Arena>(config, rate);
        arena->set_player_present(Combatant::player, false);
        return arena.release();
    } catch (...) {
        return nullptr;
    }
}

int32_t astra_expedition_set_collision(void* handle, const AstraMapRect* blockers, uint32_t count, int32_t cell_size) {
    if (!handle || cell_size <= 0 || (count && !blockers)) {
        return -1;
    }
    try {
        std::vector<ArenaBounds> shapes;
        shapes.reserve(count);
        for (uint32_t i = 0; i < count; ++i) {
            const auto rect = decode_rect(blockers[i]);
            if (!valid_rect(rect)) {
                return -1;
            }
            shapes.push_back(rect);
        }
        static_cast<Arena*>(handle)->set_collision_blocks(shapes, cell_size);
        return 0;
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_set_safe_zones(void* handle, const AstraSafeZone* zones, uint32_t count) {
    if (!handle || count > 128 || (count != 0 && !zones)) {
        return -1;
    }
    try {
        std::vector<ArenaSafeZone> safe_zones;
        safe_zones.reserve(count);
        for (uint32_t i = 0; i < count; ++i) {
            const auto& zone = zones[i];
            if (zone.radius <= 0 || zone.radius > 5'000) {
                return -1;
            }
            safe_zones.push_back({decode_point(zone.center), zone.radius});
        }
        static_cast<Arena*>(handle)->set_safe_zones(safe_zones);
        return 0;
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_set_encounter_strength(void* handle, uint32_t world_level, uint32_t health_percent, uint32_t damage_percent) {
    if (!handle) {
        return -1;
    }
    try {
        static_cast<Arena*>(handle)->set_encounter_strength({world_level, health_percent, damage_percent});
        return 0;
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_wake_npc(void* handle, uint32_t code, int32_t x, int32_t z) {
    if (!handle) {
        return -1;
    }
    try {
        static_cast<Arena*>(handle)->wake_npc(static_cast<Combatant>(code), {x, z});
        return 0;
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_set_npc_profile(void* handle, uint32_t code, const AstraPlayerProfile* profile) {
    if (!handle || !profile) {
        return -1;
    }
    try {
        auto config = ArenaConfig{}.npc;
        apply_attributes(config, *profile);
        static_cast<Arena*>(handle)->set_npc_profile(static_cast<Combatant>(code), config);
        return 0;
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_sleep_npc(void* handle, uint32_t code) {
    if (!handle) {
        return -1;
    }
    try {
        return static_cast<Arena*>(handle)->sleep_npc(static_cast<Combatant>(code)) ? 0 : 1;
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_park_npc(void* handle, uint32_t code) {
    if (!handle) {
        return -1;
    }
    try {
        static_cast<Arena*>(handle)->park_npc(static_cast<Combatant>(code));
        return 0;
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_reset_npc(void* handle, uint32_t code, int32_t x, int32_t z, uint32_t flags) {
    if (!handle || flags > 3) {
        return -1;
    }
    try {
        return static_cast<Arena*>(handle)->reset_npc(static_cast<Combatant>(code), {x, z}, (flags & 1U) != 0, (flags & 2U) != 0) ? 0 : 1;
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_damage_npc(void* handle, uint32_t source, uint32_t target, int32_t damage) {
    if (!handle) {
        return -1;
    }
    try {
        auto& arena = *static_cast<Arena*>(handle);
        const auto guard = static_cast<Combatant>(target);
        if (!arena.damage_npc(static_cast<Combatant>(source), guard, damage)) {
            return -2;
        }
        return arena.fighter(guard)->health;
    } catch (...) {
        return -1;
    }
}

int32_t astra_step_map_move(int32_t x, int32_t z, int32_t dx, int32_t dz, int32_t speed,
                            const AstraMapRect* bounds, const AstraMapRect* blockers, uint32_t blocker_count,
                            int32_t* next_x, int32_t* next_z) {
    if (!bounds || !next_x || !next_z || (blocker_count && !blockers)) {
        return -1;
    }
    const auto limit = decode_rect(*bounds);
    if (!valid_rect(limit)) {
        return -1;
    }
    try {
        std::array<ArenaBounds, stack_map_blockers> local;
        std::vector<ArenaBounds> overflow;
        auto obstacles = std::span{local.data(), std::min<std::size_t>(local.size(), blocker_count)};
        if (blocker_count > local.size()) {
            overflow.resize(blocker_count);
            obstacles = overflow;
        }
        for (uint32_t i = 0; i < blocker_count; ++i) {
            obstacles[i] = decode_rect(blockers[i]);
        }
        const Position from{x, z};
        const auto point = clip_movement(from, step_move(from, {dx, dz}, speed), &limit, obstacles);
        *next_x = point.x;
        *next_z = point.z;
        return 0;
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_set_player(void* handle, uint32_t seat, const AstraPlayerProfile* profile) {
    if (!handle) {
        return -1;
    }
    try {
        auto& arena = *static_cast<Arena*>(handle);
        if (seat >= arena.player_capacity()) {
            return -1;
        }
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

int32_t astra_expedition_restore_player(void* handle, uint32_t seat, int32_t health, uint64_t melee_wait) {
    if (!handle) {
        return -1;
    }
    try {
        auto& arena = *static_cast<Arena*>(handle);
        if (seat >= arena.player_capacity()) {
            return -1;
        }
        arena.restore_player_passage(player_combatant(seat), health, melee_wait);
        return 0;
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_recover_player(void* handle, uint32_t seat, int32_t amount) {
    if (!handle) {
        return -1;
    }
    try {
        auto& arena = *static_cast<Arena*>(handle);
        if (seat >= arena.player_capacity()) {
            return -1;
        }
        return arena.recover_player(player_combatant(seat), amount);
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_read_frame(void* handle, AstraExpeditionFrame* frame, AstraFighterView* players,
                                    uint32_t* applied, uint32_t player_count,
                                    AstraExpeditionNPC* npcs, uint32_t npc_capacity,
                                    AstraCombatEvent* events, uint32_t event_capacity) {
    if (!handle || !frame || !players || !applied || (npc_capacity && !npcs) || (event_capacity && !events)) {
        return -1;
    }
    try {
        const auto& arena = *static_cast<Arena*>(handle);
        if (player_count != arena.player_capacity()) {
            return -1;
        }
        std::fill_n(applied, player_count, 0U);
        return copy_frame(arena, *frame, {players, player_count}, {applied, player_count},
                          {npcs, npc_capacity}, {events, event_capacity});
    } catch (...) {
        return -1;
    }
}

int32_t astra_expedition_step_frame(void* handle, const AstraExpeditionCommand* commands, AstraExpeditionFrame* frame,
                                    AstraFighterView* players, uint32_t* applied, uint32_t player_count,
                                    AstraExpeditionNPC* npcs, uint32_t npc_capacity,
                                    AstraCombatEvent* events, uint32_t event_capacity) {
    if (!handle || !commands || !frame || !players || !applied || (npc_capacity && !npcs) || (event_capacity && !events)) {
        return -1;
    }
    try {
        auto& arena = *static_cast<Arena*>(handle);
        if (player_count != arena.player_capacity()) {
            return -1;
        }
        std::array<PlayerInput, arena_player_slot_limit> scratch;
        auto inputs = std::span(scratch).first(player_count);
        for (std::size_t i = 0; i < inputs.size(); ++i) {
            const auto& command = commands[i];
            const auto fighter = arena.fighter(player_combatant(i));
            const bool buff = (command.input.actions & 2U) && fighter && fighter->health > 0;
            auto& input = inputs[i];
            input = {{command.input.x, command.input.z}, (command.input.actions & 1U) != 0, buff};
            input.move_percent = command.move_percent == 0 ? 100 : std::min(command.move_percent, 100U);
            input.attack_bonus = std::clamp(command.attack_bonus, 0, 1000000);
            input.defense_bonus = std::clamp(command.defense_bonus, 0, 1000000);
            if (command.target != 0) {
                input.historical_aim = MeleeAim{static_cast<Combatant>(command.target),
                    {command.player_view_x, command.player_view_z}, {command.target_view_x, command.target_view_z}};
            }
            applied[i] = buff ? 2U : 0U;
        }
        arena.step_inputs(inputs);
        return copy_frame(arena, *frame, {players, player_count}, {applied, player_count},
                          {npcs, npc_capacity}, {events, event_capacity});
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
