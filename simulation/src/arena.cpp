#include <astra/sim/arena.hpp>
#include <astra/sim/behavior_tree.hpp>

#include "actor_store_state.hpp"
#include "checkpoint.hpp"

#include <algorithm>
#include <array>
#include <cstdlib>
#include <limits>
#include <map>
#include <stdexcept>
#include <utility>
#include <vector>

namespace astra::sim {
namespace {

struct Health {
    std::int32_t current;
};

struct NonPlayer {};

struct FighterAttributes {
    AttributeId max_health;
    AttributeId movement;
    AttributeId damage;
    AttributeId range;
};

struct AttackImpact {
    Tick tick;
    Combatant target;
    bool confirmed_in_history{};
};

struct MeleeAttack {
    std::uint32_t windup_ticks;
    std::uint32_t cooldown_ticks;
    std::optional<AttackImpact> impact{};
    Tick ready_tick{};
};

struct Intent {
    MoveDirection move{};
    bool attack{};
    std::optional<Position> destination;
    std::optional<Combatant> target;
    std::optional<MeleeAim> historical_aim;
    std::uint32_t move_percent{100};
    std::int32_t attack_bonus{};
    std::int32_t defense_bonus{};
};

struct ActiveNpc {
    entt::entity entity;
    Position spawn;
    std::unique_ptr<bt::Runner> behavior;
    EncounterStrength encounter;
};

struct DormantNpc {
    Position position;
    std::int32_t health;
    Tick ready_tick;
    std::unique_ptr<BuffSet> buffs;
    EncounterStrength encounter;
};

constexpr bool is_npc(Combatant id) noexcept {
    return id == Combatant::npc ||
        (id != Combatant::external_projectile && static_cast<std::uint32_t>(id) >= arena_first_extra_npc_code);
}

constexpr std::optional<std::size_t> player_slot(Combatant id) noexcept {
    if (is_npc(id) || id == Combatant::external_projectile) {
        return std::nullopt;
    }
    return id == Combatant::player ? 0 : static_cast<std::size_t>(id) - 1;
}

static_assert(arena_player_slot_limit < arena_first_extra_npc_code);

constexpr std::size_t streamed_checkpoint_bytes = 1024 * 1024;
constexpr std::size_t encounter_checkpoint_bytes = 12;
constexpr std::size_t dormant_checkpoint_bytes = 4 + 8 + 4 + 8 + 1 + encounter_checkpoint_bytes;
constexpr std::size_t active_npc_checkpoint_min_bytes = (4 + 8 + encounter_checkpoint_bytes) + (1 + 8 + 4 + 4 + 4 + 8 + 1);
constexpr std::size_t combat_event_checkpoint_bytes = 1 + 4 + 4 + 4;

bool valid_encounter_strength(EncounterStrength strength) noexcept {
    if (strength.world_level == 0) {
        return strength.health_percent == 100 && strength.damage_percent == 100;
    }
    return strength.world_level <= 256 && strength.health_percent >= 100 && strength.health_percent <= 100'000 &&
        strength.damage_percent >= 100 && strength.damage_percent <= 100'000;
}

void write_encounter_strength(checkpoint::Writer& writer, EncounterStrength strength) {
    writer.number(strength.world_level);
    writer.number(strength.health_percent);
    writer.number(strength.damage_percent);
}

EncounterStrength read_encounter_strength(checkpoint::Reader& reader) {
    const EncounterStrength strength{reader.number<std::uint32_t>(), reader.number<std::uint32_t>(), reader.number<std::uint32_t>()};
    checkpoint::require(valid_encounter_strength(strength));
    return strength;
}

std::int32_t scale_encounter_base(std::int32_t base, std::uint32_t percent, NumericBounds bounds) noexcept {
    return static_cast<std::int32_t>(std::clamp<std::int64_t>((std::int64_t{base} * percent + 50) / 100,
        bounds.minimum, bounds.maximum));
}

std::int32_t clamp_to_int32(std::int64_t value) noexcept {
    return static_cast<std::int32_t>(std::clamp<std::int64_t>(
        value, std::numeric_limits<std::int32_t>::min(), std::numeric_limits<std::int32_t>::max()));
}

int sign(std::int32_t value) noexcept {
    return (value > 0) - (value < 0);
}

enum class NpcTask : bt::TaskId {
    can_fight,
    winding_up,
    in_range,
    hold_position,
    attack,
    pursue,
};

bt::TaskId task(NpcTask value) noexcept {
    return static_cast<bt::TaskId>(value);
}

std::shared_ptr<const bt::Tree> npc_behavior_tree(const std::optional<bt::TreeDescription>& description) {
    using bt::NodeKind;
    using bt::TaskKind;
    static const bt::TaskCatalog tasks({
        {"can_fight", task(NpcTask::can_fight), TaskKind::condition},
        {"winding_up", task(NpcTask::winding_up), TaskKind::condition},
        {"in_range", task(NpcTask::in_range), TaskKind::condition},
        {"hold_position", task(NpcTask::hold_position), TaskKind::action},
        {"attack", task(NpcTask::attack), TaskKind::action},
        {"pursue", task(NpcTask::pursue), TaskKind::action},
    });
    if (description) {
        return std::make_shared<const bt::Tree>(*description, tasks);
    }
    static const auto tree = std::make_shared<const bt::Tree>(bt::TreeDescription{
        .root = {
            .kind = NodeKind::guard,
            .task = "can_fight",
            .children = {{
                .kind = NodeKind::priority_selector,
                .children = {
                    {.kind = NodeKind::guard, .task = "winding_up",
                     .children = {{.kind = NodeKind::action, .task = "hold_position"}}},
                    {.kind = NodeKind::guard, .task = "in_range",
                     .children = {{.kind = NodeKind::action, .task = "attack"}}},
                    {.kind = NodeKind::action, .task = "pursue"},
                },
            }},
        },
    }, tasks);
    return tree;
}

struct NpcPerception {
    Position position;
    Position destination;
    bool can_attack;
    bool can_fight;
    bool winding_up;
};

class NpcTasks final : public bt::Tasks {
public:
    NpcTasks(NpcPerception perception, Intent& intent) : perception_(perception), intent_(intent) {}

    bool test(bt::TaskContext context) const noexcept override {
        switch (static_cast<NpcTask>(context.task)) {
        case NpcTask::can_fight:
            return perception_.can_fight;
        case NpcTask::winding_up:
            return perception_.winding_up;
        case NpcTask::in_range:
            return perception_.can_attack;
        default:
            return false;
        }
    }

    bt::Status update(bt::TaskContext context) noexcept override {
        switch (static_cast<NpcTask>(context.task)) {
        case NpcTask::hold_position:
            return bt::Status::running;
        case NpcTask::attack:
            intent_.attack = true;
            return bt::Status::running;
        case NpcTask::pursue: {
            const auto origin = perception_.position;
            const auto destination = perception_.destination;
            intent_.move = {(destination.x > origin.x) - (destination.x < origin.x),
                            (destination.z > origin.z) - (destination.z < origin.z)};
            intent_.destination = destination;
            return bt::Status::running;
        }
        default:
            return bt::Status::failure;
        }
    }

private:
    NpcPerception perception_;
    Intent& intent_;
};

// Authored arena tuning uses 60 Hz units. Convert once when instantiating a
// fighter so the wire and the prediction step share the actual integer speed.
std::uint32_t duration_at_rate(std::uint32_t duration, std::uint32_t rate) {
    if (duration == 0) return 0;
    const auto ticks = (std::uint64_t{duration} * rate + ticks_per_second / 2) / ticks_per_second;
    if (ticks > std::numeric_limits<std::uint32_t>::max()) throw std::out_of_range("duration exceeds tick range");
    return static_cast<std::uint32_t>(std::max<std::uint64_t>(1, ticks));
}

FighterDescription describe_fighter(const FighterConfig& config, std::uint32_t rate) {
    if (config.move_units_per_tick < 0) throw std::invalid_argument("movement speed must be nonnegative");
    const auto speed = clamp_to_int32((std::int64_t{config.move_units_per_tick} * ticks_per_second + rate / 2) / rate);
    return {
        .actor = {{
            {"max_health", config.max_health},
            {"move_units_per_tick", speed},
            {"attack_damage", config.melee.damage},
            {"attack_range", config.melee.range},
        }},
        .spawn = config.spawn,
        .max_health_attribute = "max_health",
        .movement_attribute = "move_units_per_tick",
        .damage_attribute = "attack_damage",
        .range_attribute = "attack_range",
        .windup_ticks = duration_at_rate(config.melee.windup_ticks, rate),
        .cooldown_ticks = duration_at_rate(config.melee.cooldown_ticks, rate),
    };
}

ArenaDescription describe_arena(const ArenaConfig& config, std::uint32_t rate) {
    if (rate == 0 || rate > 240) throw std::invalid_argument("room tick rate must be in 1..240");
    if (config.attack_buff_bonus < 0) {
        throw std::invalid_argument("The attack buff bonus must be nonnegative.");
    }
    ArenaDescription description{
        .attributes = AttributeCatalog({
            {.name = "max_health", .type = AttributeType::integer, .minimum = 1},
            {.name = "move_units_per_tick", .type = AttributeType::integer, .minimum = 0},
            {.name = "attack_damage", .type = AttributeType::integer, .minimum = 0},
            {.name = "attack_range", .type = AttributeType::integer, .minimum = 0},
        }),
        .player = describe_fighter(config.player, rate),
        .npc = describe_fighter(config.npc, rate),
        .player_capacity = config.player_capacity,
        .bounds = config.bounds,
        .blockers = config.blockers,
        .npc_detection_range = config.npc_detection_range,
        .stream_npcs = config.stream_npcs,
    };
    if (config.attack_buff_duration_ticks != 0) {
        description.player_attack_buff = BuffDefinition{
            .type = arena_attack_buff_type,
            .modifiers = {{description.player.damage_attribute, config.attack_buff_bonus}},
            .duration_ticks = duration_at_rate(config.attack_buff_duration_ticks, rate),
        };
    }
    for (const auto& npc : config.additional_npcs) {
        description.additional_npcs.push_back(describe_fighter(npc, rate));
    }
    return description;
}

} // namespace

Position step_move(Position position, MoveDirection direction, std::int32_t units_per_tick) noexcept {
    const int x = sign(direction.x);
    const int z = sign(direction.z);
    std::int64_t distance = std::max(0, units_per_tick);
    if (x != 0 && z != 0) {
        // Fixed-point approximation of 1/sqrt(2), rounded to the nearest unit.
        distance = (distance * 707'107 + 500'000) / 1'000'000;
    }

    return {clamp_to_int32(position.x + x * distance), clamp_to_int32(position.z + z * distance)};
}

Position clip_movement(Position from, Position to, const ArenaBounds* bounds,
                       std::span<const ArenaBounds> blockers) noexcept {
    if (bounds) {
        to.x = std::clamp(to.x, bounds->minimum.x, bounds->maximum.x);
        to.z = std::clamp(to.z, bounds->minimum.z, bounds->maximum.z);
    }
    // Sweep X first, then Z. Both authority and prediction use this order
    // for corner slides and for steps longer than the obstacle is wide.
    for (const auto& block : blockers) {
        if (from.z < block.minimum.z || from.z > block.maximum.z) {
            continue;
        }
        if (from.x < block.minimum.x && to.x >= block.minimum.x) {
            to.x = block.minimum.x - 1;
        } else if (from.x > block.maximum.x && to.x <= block.maximum.x) {
            to.x = block.maximum.x + 1;
        }
    }
    for (const auto& block : blockers) {
        if (to.x < block.minimum.x || to.x > block.maximum.x) {
            continue;
        }
        if (from.z < block.minimum.z && to.z >= block.minimum.z) {
            to.z = block.minimum.z - 1;
        } else if (from.z > block.maximum.z && to.z <= block.maximum.z) {
            to.z = block.maximum.z + 1;
        }
    }
    return to;
}

static bool inside_blocker(Position point, std::span<const ArenaBounds> blockers) noexcept {
    return std::ranges::any_of(blockers, [point](const auto& block) {
        return point.x >= block.minimum.x && point.x <= block.maximum.x &&
            point.z >= block.minimum.z && point.z <= block.maximum.z;
    });
}

namespace {

struct SegmentFraction {
    std::uint64_t numerator;
    std::uint64_t denominator;

    bool operator<(const SegmentFraction& other) const noexcept {
        // Both terms are bounded by the distance between two int32 endpoints.
        return numerator * other.denominator < other.numerator * denominator;
    }
};

bool restrict_segment_axis(std::int32_t start, std::int32_t end, std::int32_t minimum, std::int32_t maximum,
                           SegmentFraction& lower, SegmentFraction& upper) noexcept {
    const auto delta = std::int64_t{end} - start;
    if (delta == 0) {
        return start >= minimum && start <= maximum;
    }
    const auto length = std::abs(delta);
    const auto enter = delta > 0 ? std::int64_t{minimum} - start : std::int64_t{start} - maximum;
    const auto exit = delta > 0 ? std::int64_t{maximum} - start : std::int64_t{start} - minimum;
    if (exit < 0 || enter > length) {
        return false;
    }
    lower = std::max(lower, SegmentFraction{static_cast<std::uint64_t>(std::max<std::int64_t>(0, enter)),
                                           static_cast<std::uint64_t>(length)});
    upper = std::min(upper, SegmentFraction{static_cast<std::uint64_t>(std::min(length, exit)),
                                           static_cast<std::uint64_t>(length)});
    return !(upper < lower);
}

bool segment_intersects(Position from, Position to, const ArenaBounds& block) noexcept {
    SegmentFraction lower{0, 1}, upper{1, 1};
    return restrict_segment_axis(from.x, to.x, block.minimum.x, block.maximum.x, lower, upper) &&
           restrict_segment_axis(from.z, to.z, block.minimum.z, block.maximum.z, lower, upper);
}

std::int64_t path_distance(Position from, Position to) noexcept {
    return std::abs(std::int64_t{to.x} - from.x) + std::abs(std::int64_t{to.z} - from.z);
}

std::int32_t cell_at(std::int32_t coordinate, std::int32_t cell_size) noexcept {
    return coordinate / cell_size - (coordinate % cell_size < 0);
}

class MovementCollision {
public:
    explicit MovementCollision(std::vector<ArenaBounds> initial) : blocks_(std::move(initial)) {}

    void replace(std::span<const ArenaBounds> blocks, std::int32_t cell_size) {
        if (cell_size <= 0) {
            throw std::invalid_argument("Collision cell size must be positive.");
        }
        std::vector<ArenaBounds> next_blocks(blocks.begin(), blocks.end());
        Columns next_columns;
        // The authored map catalog applies the same limit to the full release.
        std::int64_t references_left = 1 << 20;
        for (std::size_t id = 0; id < next_blocks.size(); ++id) {
            const auto& [min, max] = next_blocks[id];
            if (min.x > max.x || min.z > max.z) {
                throw std::invalid_argument("Invalid collision block.");
            }
            const auto [first, last] = envelope(min, max, cell_size);
            const auto width = static_cast<std::int64_t>(last.x) - first.x + 1;
            const auto depth = static_cast<std::int64_t>(last.z) - first.z + 1;
            if (depth > references_left / width) {
                throw std::invalid_argument("Collision tiles exceed the reference budget.");
            }
            references_left -= width * depth;
            for (std::int64_t x = first.x; x <= last.x; ++x) {
                auto& column = next_columns[static_cast<std::int32_t>(x)];
                for (std::int64_t z = first.z; z <= last.z; ++z) {
                    column[static_cast<std::int32_t>(z)].push_back(id);
                }
            }
        }
        marked_.resize(next_blocks.size());
        blocks_ = std::move(next_blocks);
        columns_ = std::move(next_columns);
        cell_size_ = cell_size;
        last_envelope_.reset();
    }

    std::span<const ArenaBounds> for_path(Position from, Position to) {
        if (cell_size_ == 0) return blocks_;
        const auto query = envelope(from, to, cell_size_);
        if (last_envelope_ == query) return candidates_;
        ids_.clear();
        const auto& [first, last] = query;
        for (auto x = columns_.lower_bound(first.x); x != columns_.end() && x->first <= last.x; ++x) {
            auto& rows = x->second;
            for (auto z = rows.lower_bound(first.z); z != rows.end() && z->first <= last.z; ++z) {
                for (const auto id : z->second) {
                    if (!marked_[id]) {
                        ids_.push_back(id);
                        marked_[id] = true;
                    }
                }
            }
        }
        // Obstacles are supplied in authored order, matching unindexed clipping.
        std::ranges::sort(ids_);
        candidates_.clear();
        if (candidates_.capacity() < ids_.size()) {
            candidates_.reserve(std::max(ids_.size(), candidates_.capacity() * 2));
        }
        for (const auto id : ids_) {
            candidates_.push_back(blocks_[id]);
            marked_[id] = false;
        }
        last_envelope_ = query;
        return candidates_;
    }

    bool contains(Position point) {
        return inside_blocker(point, for_path(point, point));
    }

    std::optional<ArenaBounds> touching(Position from, Position to) {
        const auto candidates = for_path(from, to);
        const auto hit = std::ranges::find_if(candidates, [=](const auto& block) {
            return segment_intersects(from, to, block);
        });
        return hit == candidates.end() ? std::nullopt : std::optional{*hit};
    }

private:
    using Envelope = std::pair<Position, Position>;
    using Columns = std::map<std::int32_t, std::map<std::int32_t, std::vector<std::size_t>>>;

    static Envelope envelope(Position from, Position to, std::int32_t cell_size) noexcept {
        return {{cell_at(std::min(from.x, to.x), cell_size), cell_at(std::min(from.z, to.z), cell_size)},
                {cell_at(std::max(from.x, to.x), cell_size), cell_at(std::max(from.z, to.z), cell_size)}};
    }

    std::vector<ArenaBounds> blocks_;
    Columns columns_;
    std::int32_t cell_size_{};
    std::optional<Envelope> last_envelope_;
    std::vector<std::uint8_t> marked_;
    std::vector<std::size_t> ids_;
    std::vector<ArenaBounds> candidates_;
};

} // namespace

bool is_in_range(Position origin, Position target, std::int32_t radius) noexcept {
    const auto x = std::abs(static_cast<std::int64_t>(target.x) - origin.x);
    const auto z = std::abs(static_cast<std::int64_t>(target.z) - origin.z);
    const auto limit = static_cast<std::int64_t>(radius);

    // Reject distant points before squaring, so the sum stays within int64.
    return x <= limit && z <= limit && x * x + z * z <= limit * limit;
}

struct Arena::State {
    std::vector<ArenaSafeZone> safe_zones;
    explicit State(ArenaDescription description)
        : actors(std::move(description.attributes)), registry(actors.state_->registry),
          npc_tree(npc_behavior_tree(description.npc_behavior)),
          npc_initial_variables(std::move(description.npc_initial_variables)),
          npc_trace_capacity(description.npc_trace_capacity),
          player_attack_buff(std::move(description.player_attack_buff)),
          player_template(std::move(description.player)), npc_template(std::move(description.npc)),
          bounds(description.bounds), collision(std::move(description.blockers)),
          npc_detection_range(description.npc_detection_range), stream_npcs(description.stream_npcs) {
        if (description.player_capacity == 0 || description.player_capacity > arena_player_slot_limit ||
            description.additional_npcs.size() >= arena_max_npcs || npc_detection_range < 0 ||
            (stream_npcs && !description.additional_npcs.empty()) ||
            (bounds && (bounds->minimum.x > bounds->maximum.x || bounds->minimum.z > bounds->maximum.z))) {
            throw std::invalid_argument("Invalid arena bounds or fighter capacity.");
        }
        player_entities.resize(description.player_capacity, entt::null);
        players.reserve(description.player_capacity);
        for (std::size_t i = 0; i < description.player_capacity; ++i) {
            players.push_back(player_combatant(i));
        }
        combatants = players;
        player_entities[0] = configure_fighter(player_template);
        if (!stream_npcs) {
            add_npc(Combatant::npc, npc_template, npc_template.spawn);
            for (const auto& fighter : description.additional_npcs) {
                add_npc(npc_combatant(npcs.size()), fighter, fighter.spawn);
            }
        }
        if (player_attack_buff) {
            // Use the same validation as an in-game application, on a copy of the initial attributes.
            auto initial_attributes = registry.get<BuffSet>(player_entities[0]);
            (void)initial_attributes.apply(*player_attack_buff, 0);
        }
        events.reserve(combatants.size() * 3);
    }

    [[nodiscard]] Position in_bounds(Position point) const noexcept {
        if (!bounds) {
            return point;
        }
        return {std::clamp(point.x, bounds->minimum.x, bounds->maximum.x),
                std::clamp(point.z, bounds->minimum.z, bounds->maximum.z)};
    }

    entt::entity add_npc(Combatant id, const FighterDescription& fighter, Position spawn) {
        const auto count = npcs.size() + 1;
        if (npcs.capacity() < count) {
            const auto capacity = std::max(count, 2 * npcs.capacity());
            combatants.reserve(players.size() + capacity);
            impacts.reserve(players.size() + capacity);
            npcs.reserve(capacity);
        }
        auto runner = std::make_unique<bt::Runner>(bt::RunnerDescription{
            .tree = npc_tree, .initial_variables = npc_initial_variables,
            .trace_capacity = npc_trace_capacity,
        });
        const auto entity = configure_fighter(fighter);
        try {
            registry.emplace<NonPlayer>(entity);
            active_npcs.emplace(id, ActiveNpc{entity, spawn, std::move(runner), {}});
        } catch (...) {
            registry.destroy(entity);
            throw;
        }
        const auto index = std::ranges::lower_bound(npcs, id) - npcs.begin();
        npcs.insert(npcs.begin() + index, id);
        combatants.insert(combatants.begin() + static_cast<std::ptrdiff_t>(players.size()) + index, id);
        return entity;
    }

    [[nodiscard]] const FighterDescription& npc_profile(Combatant id) const noexcept {
        const auto profile = npc_profiles.find(id);
        return profile == npc_profiles.end() ? npc_template : profile->second;
    }

    void wake_npc(Combatant id, Position spawn) {
        if (!stream_npcs || !is_npc(id)) {
            throw std::invalid_argument("Expected a streamed NPC identifier.");
        }
        if (active_npcs.contains(id)) {
            return;
        }
        auto fighter = npc_profile(id);
        fighter.spawn = spawn;
        const auto cold = dormant_npcs.find(id);
        if (cold == dormant_npcs.end()) {
            add_npc(id, fighter, spawn);
            if (encounter_strength.world_level != 0) {
                apply_encounter_strength(id, active_npcs.at(id), encounter_strength);
            }
            return;
        }
        const auto& saved = cold->second;
        fighter.spawn = saved.position;
        const auto entity = add_npc(id, fighter, spawn);
        if (saved.buffs) {
            auto& buffs = registry.get<BuffSet>(entity);
            buffs = std::move(*saved.buffs);
            buffs.advance_to(tick);
        } else if (saved.encounter.world_level != 0) {
            apply_encounter_strength(id, active_npcs.at(id), saved.encounter);
        }
        registry.get<Health>(entity).current = saved.health;
        clamp_health(entity);
        auto& active = active_npcs.at(id);
        active.encounter = saved.encounter;
        if (active.encounter.world_level == 0 && encounter_strength.world_level != 0) {
            apply_encounter_strength(id, active, encounter_strength);
        }
        registry.get<MeleeAttack>(entity).ready_tick = saved.ready_tick;
        dormant_npcs.erase(cold);
    }

    [[nodiscard]] bool sleep_npc(Combatant id, bool cancel_impacts = false) {
        if (!stream_npcs || !is_npc(id)) {
            throw std::invalid_argument("Expected a streamed NPC identifier.");
        }
        const auto entry = active_npcs.find(id);
        if (entry == active_npcs.end()) {
            return true;
        }
        const auto entity = entry->second.entity;
        auto [position, health, attack, buffs] = registry.get<Position, Health, MeleeAttack, BuffSet>(entity);
        if (cancel_impacts) {
            cancel_impacts_targeting(id);
            attack.impact.reset();
        } else if (attack.impact || std::ranges::any_of(players, [&](Combatant seat) {
                const auto player = entity_for(seat);
                if (player == entt::null) return false;
                const auto& impact = registry.get<MeleeAttack>(player).impact;
                return impact && impact->target == id;
            })) {
            return false;
        }
        const auto maximum = fighter_attribute(entity, &FighterAttributes::max_health);
        const bool changed_buffs = buffs.next_handle_ != 1;
        if (position != entry->second.spawn || health.current != maximum || attack.ready_tick != 0 || changed_buffs ||
            entry->second.encounter.world_level != 0) {
            const bool retain_attributes = changed_buffs ||
                (entry->second.encounter.world_level == 0 && encounter_strength.world_level != 0);
            dormant_npcs.emplace(id, DormantNpc{position, health.current, attack.ready_tick,
                retain_attributes ? std::make_unique<BuffSet>(buffs) : nullptr, entry->second.encounter});
        }
        erase_active_npc(id, entity);
        return true;
    }

    void cancel_impacts_targeting(Combatant id) {
        for (const auto player : players) {
            const auto entity = entity_for(player);
            if (entity != entt::null) {
                auto& attack = registry.get<MeleeAttack>(entity);
                if (attack.impact && attack.impact->target == id) {
                    attack.impact.reset();
                }
            }
        }
    }

    [[nodiscard]] bool reset_npc(Combatant id, Position spawn, bool keep_awake, bool rebuild) {
        if (!stream_npcs || !is_npc(id)) {
            throw std::invalid_argument("Expected a streamed NPC identifier.");
        }
        const auto entry = active_npcs.find(id);
        if (entry == active_npcs.end()) {
            const auto dormant = dormant_npcs.find(id);
            if (!rebuild && (dormant == dormant_npcs.end() || dormant->second.health > 0)) {
                throw std::invalid_argument("Expected a defeated dormant NPC.");
            }
            if (dormant != dormant_npcs.end()) {
                dormant_npcs.erase(dormant);
            }
            return false;
        }
        if (!rebuild && alive(id)) {
            throw std::invalid_argument("Expected a defeated active NPC.");
        }
        cancel_impacts_targeting(id);
        erase_active_npc(id, entry->second.entity);
        if (keep_awake) {
            wake_npc(id, spawn);
        }
        return keep_awake;
    }

    void erase_active_npc(Combatant id, entt::entity entity) {
        const auto index = std::ranges::lower_bound(npcs, id) - npcs.begin();
        npcs.erase(npcs.begin() + index);
        combatants.erase(combatants.begin() + static_cast<std::ptrdiff_t>(players.size()) + index);
        registry.destroy(entity);
        active_npcs.erase(id);
    }

    void apply_encounter_strength(Combatant id, ActiveNpc& npc, EncounterStrength strength) {
        const auto maximum = fighter_attribute(npc.entity, &FighterAttributes::max_health);
        auto& buffs = registry.get<BuffSet>(npc.entity);
        const auto scale_base = [&](const std::string& name, std::uint32_t percent) {
            const auto bounds = actors.catalog().numeric_bounds(buffs.require_attribute(name)).value();
            const auto& attributes = npc_profile(id).actor.attributes;
            const auto authored = std::ranges::find(attributes, name, &NamedAttributeValue::name);
            if (authored == attributes.end()) {
                throw std::logic_error("Missing authored NPC combat attribute.");
            }
            const auto& base = authored->base;
            AttributeValue scaled;
            if (const auto* fixed = std::get_if<FixedPoint>(&base)) {
                scaled = FixedPoint{scale_encounter_base(fixed->raw, percent, bounds)};
            } else {
                scaled = scale_encounter_base(std::get<std::int32_t>(base), percent, bounds);
            }
            if (buffs.base(name).value() != scaled) {
                buffs.set_base(name, std::move(scaled));
            }
        };
        scale_base(npc_template.max_health_attribute, strength.health_percent);
        scale_base(npc_template.damage_attribute, strength.damage_percent);
        const auto new_maximum = fighter_attribute(npc.entity, &FighterAttributes::max_health);
        auto& health = registry.get<Health>(npc.entity).current;
        if (health > 0) {
            health = static_cast<std::int32_t>(std::clamp<std::int64_t>(std::int64_t{health} + new_maximum - maximum, 1, new_maximum));
        }
    }

    void start_encounter(ActiveNpc& npc) {
        if (npc.encounter.world_level == 0) {
            npc.encounter = encounter_strength;
        }
    }

    entt::entity configure_fighter(const FighterDescription& description) {
        const auto position = in_bounds(description.spawn);
        if (collision.contains(position)) {
            throw std::invalid_argument("Fighter spawn overlaps an obstacle.");
        }
        const auto actor = actors.spawn(description.actor);
        const auto entity = actors.state_->entity_for(actor);
        try {
            const auto& attributes = actors.attributes(actor);
            const auto bind = [&](const std::string& name, std::int32_t minimum, bool allow_decimal = false) {
                const auto id = attributes.require_attribute(name);
                const auto type = actors.catalog().definition(id).type;
                if (type != AttributeType::integer && !(allow_decimal && type == AttributeType::decimal)) {
                    throw AttributeError(AttributeErrorCode::type_mismatch, name);
                }
                if (actors.catalog().numeric_bounds(id)->minimum < minimum) {
                    throw AttributeError(AttributeErrorCode::invalid_definition, name);
                }
                return id;
            };
            const FighterAttributes fields{
                bind(description.max_health_attribute, 1), bind(description.movement_attribute, 0),
                bind(description.damage_attribute, 0, true), bind(description.range_attribute, 0),
            };
            const auto maximum = std::get<std::int32_t>(attributes.effective(fields.max_health).value());
            const auto current = description.current_health.value_or(maximum);
            if (current < 0 || current > maximum) {
                throw std::invalid_argument("Current health must be between zero and the actor's maximum health.");
            }
            registry.emplace<FighterAttributes>(entity, fields);
            registry.emplace<Position>(entity, position);
            registry.emplace<Health>(entity, current);
            registry.emplace<MeleeAttack>(entity, description.windup_ticks, description.cooldown_ticks);
            registry.emplace<Intent>(entity);
        } catch (...) {
            registry.destroy(entity);
            throw;
        }
        return entity;
    }

    entt::entity& player_entity(Combatant seat) {
        const auto slot = player_slot(seat);
        if (!slot || *slot >= player_entities.size()) {
            throw std::invalid_argument("Expected a player seat.");
        }
        return player_entities[*slot];
    }

    void spawn_player(Combatant seat, FighterDescription fighter, std::optional<Position> position) {
        auto& entity = player_entity(seat);
        if (entity != entt::null) {
            throw std::invalid_argument("The player seat is occupied.");
        }
        if (position) {
            fighter.spawn = *position;
        } else if (seat != Combatant::player) {
            const auto slot = static_cast<int>(*player_slot(seat));
            fighter.spawn.x = clamp_to_int32(static_cast<std::int64_t>(fighter.spawn.x) - 700 * (slot % 3));
            fighter.spawn.z = clamp_to_int32(static_cast<std::int64_t>(fighter.spawn.z) + 900 * (1 + slot / 3));
        }
        if (collision.contains(in_bounds(fighter.spawn))) {
            fighter.spawn = player_template.spawn;
        }
        entity = configure_fighter(fighter);
    }

    void set_player_present(Combatant seat, bool present) {
        auto& entity = player_entity(seat);
        if (present && entity == entt::null) {
            spawn_player(seat, player_template, std::nullopt);
        } else if (!present && entity != entt::null) {
            registry.destroy(entity);
            entity = entt::null;
            for (const auto who : combatants) {
                if (const auto remaining = entity_for(who); remaining != entt::null) {
                    auto& attack = registry.get<MeleeAttack>(remaining);
                    if (attack.impact && attack.impact->target == seat) {
                        attack.impact.reset();
                    }
                    auto& intent = registry.get<Intent>(remaining);
                    if (intent.target == seat) {
                        intent.target.reset();
                    }
                }
            }
        }
    }

    [[nodiscard]] bool in_safe_zone(Position point) const noexcept {
        return std::ranges::any_of(safe_zones, [=](const ArenaSafeZone& zone) {
            return is_in_range(zone.center, point, zone.radius);
        });
    }

    [[nodiscard]] bool crosses_safe_zone(Position from, Position to) const noexcept {
        // Movement sweeps X first and then Z. Test the same path against
        // the circle, including steps whose endpoints are both outside.
        return std::ranges::any_of(safe_zones, [=](const ArenaSafeZone& zone) {
            const Position closest_x{std::clamp(zone.center.x, std::min(from.x, to.x), std::max(from.x, to.x)), from.z};
            const Position closest_z{to.x, std::clamp(zone.center.z, std::min(from.z, to.z), std::max(from.z, to.z))};
            return is_in_range(zone.center, closest_x, zone.radius) || is_in_range(zone.center, closest_z, zone.radius);
        });
    }

    [[nodiscard]] std::optional<Combatant> nearest_target(Combatant source,
            std::span<const Combatant> candidates, std::int32_t detection_range = 0) const {
        const auto origin = registry.get<Position>(entity_for(source));
        const auto respect_safe_zones = is_npc(source) && !safe_zones.empty();
        auto best_distance = std::numeric_limits<std::int64_t>::max();
        std::optional<Combatant> nearest;
        for (const auto candidate : candidates) {
            if (!alive(candidate)) {
                continue;
            }
            const auto target = registry.get<Position>(entity_for(candidate));
            if (respect_safe_zones && in_safe_zone(target)) {
                continue;
            }
            if (detection_range > 0 && !is_in_range(origin, target, detection_range)) {
                continue;
            }
            const auto distance = std::abs(static_cast<std::int64_t>(target.x) - origin.x) +
                                  std::abs(static_cast<std::int64_t>(target.z) - origin.z);
            if (distance < best_distance) {
                best_distance = distance;
                nearest = candidate;
            }
        }
        return nearest;
    }

    Position detour(Position from, Position target, const ArenaBounds& block) {
        const auto left = clamp_to_int32(std::int64_t{block.minimum.x} - 1);
        const auto right = clamp_to_int32(std::int64_t{block.maximum.x} + 1);
        const auto top = clamp_to_int32(std::int64_t{block.minimum.z} - 1);
        const auto bottom = clamp_to_int32(std::int64_t{block.maximum.z} + 1);
        const std::array corners{Position{left, top}, Position{left, bottom}, Position{right, top}, Position{right, bottom}};
        Position next = from;
        auto best = std::numeric_limits<std::int64_t>::max();
        // A local rectangle needs at most two corners. Each leg is checked
        // against currently resident blockers. Ties keep authored axis order.
        for (const auto entry : corners) {
            if (entry == from || in_bounds(entry) != entry || collision.touching(from, entry)) {
                continue;
            }
            const auto distance = path_distance(from, entry);
            for (const auto exit : corners) {
                if (in_bounds(exit) != exit || collision.touching(entry, exit) || collision.touching(exit, target)) {
                    continue;
                }
                const auto route = distance + path_distance(entry, exit) + path_distance(exit, target);
                if (route < best) {
                    best = route;
                    next = entry;
                }
            }
        }
        return next;
    }

    void step(std::span<const PlayerInput> inputs) {
        ++tick;
        events.clear();
        last_npc_steps = 0;
        last_movement_blockers_tested = 0;

        actors.advance_to(tick);
        const PlayerInput idle{};
        for (std::size_t i = 0; i < players.size(); ++i) {
            const auto player = players[i];
            const auto entity = entity_for(player);
            if (entity == entt::null) {
                continue;
            }
            clamp_health(entity);
            const auto& input = i < inputs.size() ? inputs[i] : idle;
            auto& intent = registry.get<Intent>(entity);
            intent = {.move = input.move, .attack = input.attack, .move_percent = input.move_percent,
                .attack_bonus = input.attack_bonus, .defense_bonus = input.defense_bonus};
            if (input.attack) {
                if (input.historical_aim) {
                    if (active_npcs.contains(input.historical_aim->target)) {
                        intent.target = input.historical_aim->target;
                        intent.historical_aim = input.historical_aim;
                    }
                } else {
                    intent.target = nearest_target(player, npcs);
                }
            }
            if (input.activate_attack_buff && player_attack_buff && alive(player)) {
                (void)registry.get<BuffSet>(entity).apply(*player_attack_buff, 0);
                clamp_health(entity);
            }
        }

        for (const auto id : npcs) {
            auto& active = active_npcs.at(id);
            const auto npc = active.entity;
            clamp_health(npc);
            const bool can_fight = registry.get<Health>(npc).current > 0;
            if (!can_fight) {
                registry.get<Intent>(npc) = {};
                if (stream_npcs) continue;
            }
            const auto target = can_fight ? nearest_target(id, players, npc_detection_range) : std::nullopt;
            const auto position = registry.get<Position>(npc);
            auto& intent = registry.get<Intent>(npc);
            intent = {.target = target};
            const auto winding_up = registry.get<MeleeAttack>(npc).impact.has_value();
            NpcPerception perception{position, position, false, can_fight && target.has_value(), winding_up};
            if (perception.can_fight && !winding_up) {
                const auto destination = registry.get<Position>(entity_for(*target));
                const auto block = collision.touching(position, destination);
                perception.can_attack = !block && is_in_range(position, destination, fighter_attribute(npc, &FighterAttributes::range));
                perception.destination = block ? detour(position, destination, *block) : destination;
            }
            NpcTasks tasks(perception, intent);
            (void)active.behavior->tick(tick, tasks);
            if (intent.attack || intent.move.x != 0 || intent.move.z != 0) {
                start_encounter(active);
            }
            ++last_npc_steps;
        }

        move_fighters();
        start_attacks();
        resolve_attacks();
    }

    void move_fighters() {
        auto moving = registry.view<Position, const BuffSet, const FighterAttributes, const Health, const Intent>();
        for (auto [entity, position, buffs, fields, health, intent] : moving.each()) {
            if (health.current == 0) {
                continue;
            }

            const auto base_speed = std::get<std::int32_t>(buffs.effective(fields.movement).value());
            const auto speed = static_cast<std::int32_t>(std::int64_t{base_speed} * intent.move_percent / 100);
            Position next = step_move(position, intent.move, speed);
            if (intent.destination) {
                const auto& goal = *intent.destination;
                next.x = std::clamp(next.x, std::min(position.x, goal.x), std::max(position.x, goal.x));
                next.z = std::clamp(next.z, std::min(position.z, goal.z), std::max(position.z, goal.z));
            }
            next = in_bounds(next);
            if (next == position) {
                continue;
            }
            const auto blockers = collision.for_path(position, next);
            last_movement_blockers_tested += blockers.size();
            next = clip_movement(position, next, nullptr, blockers);
            if (safe_zones.empty() || !registry.all_of<NonPlayer>(entity) || !crosses_safe_zone(position, next)) {
                position = next;
            }
        }
    }

    void start_attacks() {
        for (const Combatant source : combatants) {
            if (!alive(source)) {
                continue;
            }
            const auto attacker = entity_for(source);
            auto& attack = registry.get<MeleeAttack>(attacker);
            const auto& intent = registry.get<Intent>(attacker);
            if (!intent.attack || !intent.target || !alive(*intent.target) || attack.impact || tick < attack.ready_tick) {
                continue;
            }
            const bool in_range = intent.historical_aim
                ? melee_reachable(intent.historical_aim->player_at_view_tick, intent.historical_aim->target_at_view_tick,
                                  fighter_attribute(attacker, &FighterAttributes::range))
                : in_attack_range(source, *intent.target);
            if (!in_range) {
                continue;
            }
            if (!is_npc(source)) {
                start_encounter(active_npcs.at(*intent.target));
            }
            attack.impact = AttackImpact{tick + attack.windup_ticks, *intent.target, intent.historical_aim.has_value()};
            attack.ready_tick = attack.impact->tick + attack.cooldown_ticks;
            events.push_back({CombatEventKind::attack_started, tick, source, *intent.target});
        }
    }

    void resolve_attacks() {
        impacts.clear();

        // Evaluate all impacts before applying damage, so same-tick attacks can trade.
        for (const Combatant source : combatants) {
            const auto attacker = entity_for(source);
            if (attacker == entt::null) {
                continue;
            }
            auto& attack = registry.get<MeleeAttack>(attacker);
            if (!attack.impact || attack.impact->tick > tick) {
                continue;
            }

            const auto target = attack.impact->target;
            const bool confirmed = attack.impact->confirmed_in_history;
            attack.impact.reset();
            const bool hit = alive(target) && (confirmed || in_attack_range(source, target));
            impacts.push_back({
                hit ? CombatEventKind::attack_hit : CombatEventKind::attack_missed,
                tick, source, target, hit ? fighter_attribute(attacker, &FighterAttributes::damage) : 0,
            });
        }

        for (const auto& impact : impacts) {
            if (impact.kind == CombatEventKind::attack_hit) {
                resolve_hit(impact.source, impact.target, impact.damage);
            } else {
                events.push_back(impact);
            }
        }
    }

    void resolve_hit(Combatant source, Combatant target, std::int32_t damage) {
        const auto victim = entity_for(target);
        if (!is_npc(target) && !safe_zones.empty() && in_safe_zone(registry.get<Position>(victim))) {
            events.push_back({CombatEventKind::attack_missed, tick, source, target});
            return;
        }
        auto& health = registry.get<Health>(victim);
        const bool was_alive = health.current > 0;
        damage = std::min(std::max(0, damage - registry.get<Intent>(victim).defense_bonus), health.current);
        health.current -= damage;
        events.push_back({CombatEventKind::attack_hit, tick, source, target, damage});
        if (was_alive && health.current == 0) {
            registry.get<MeleeAttack>(victim).impact.reset();
            events.push_back({CombatEventKind::defeated, tick, source, target});
        }
    }

    [[nodiscard]] bool damage_npc(Combatant owner, Combatant target, std::int32_t damage) {
        if (damage <= 0 || is_npc(owner) ||
            (owner != Combatant::external_projectile && entity_for(owner) == entt::null) || !is_npc(target) || !alive(target)) {
            return false;
        }
        start_encounter(active_npcs.at(target));
        resolve_hit(owner, target, damage);
        return true;
    }

    [[nodiscard]] FighterSnapshot fighter_snapshot(Combatant who) const {
        const auto entity = require_fighter(who);
        const auto& health = registry.get<Health>(entity);
        const auto& attack = registry.get<MeleeAttack>(entity);
        return {
            registry.get<Position>(entity), health.current, fighter_attribute(entity, &FighterAttributes::max_health),
            fighter_attribute(entity, &FighterAttributes::damage), fighter_attribute(entity, &FighterAttributes::range),
            attack.impact ? std::optional{attack.impact->tick} : std::nullopt, attack.ready_tick, attack.windup_ticks,
            is_npc(who) ? registry.get<Intent>(entity).target : std::nullopt,
        };
    }

    [[nodiscard]] std::int32_t fighter_attribute(entt::entity entity, AttributeId FighterAttributes::* field) const {
        const auto attribute = registry.get<FighterAttributes>(entity).*field;
        const auto value = registry.get<BuffSet>(entity).effective(attribute).value();
        const auto* decimal = std::get_if<FixedPoint>(&value);
        // The arena spends whole health points per hit.
        const auto base = decimal ? decimal->raw / FixedPoint::scale : std::get<std::int32_t>(value);
        if (field == &FighterAttributes::damage && registry.all_of<Intent>(entity)) {
            return std::min(1000000, base + registry.get<Intent>(entity).attack_bonus);
        }
        return base;
    }

    [[nodiscard]] bool melee_reachable(Position from, Position to, std::int32_t range) {
        return is_in_range(from, to, range) && !collision.touching(from, to);
    }

    [[nodiscard]] bool in_attack_range(Combatant source, Combatant target) {
        return melee_reachable(registry.get<Position>(entity_for(source)),
                               registry.get<Position>(entity_for(target)),
                               fighter_attribute(entity_for(source), &FighterAttributes::range));
    }

    [[nodiscard]] bool alive(Combatant who) const {
        const auto entity = entity_for(who);
        return entity != entt::null && registry.get<Health>(entity).current > 0;
    }

    [[nodiscard]] entt::entity entity_for(Combatant who) const {
        if (const auto slot = player_slot(who)) {
            return *slot < player_entities.size() ? player_entities[*slot] : entt::null;
        }
        const auto active = active_npcs.find(who);
        return active != active_npcs.end() ? active->second.entity : entt::null;
    }

    [[nodiscard]] entt::entity require_fighter(Combatant who) const {
        const auto entity = entity_for(who);
        if (entity == entt::null) {
            throw std::out_of_range("Combatant is not present.");
        }
        return entity;
    }

    void clamp_health(entt::entity entity) {
        auto& health = registry.get<Health>(entity);
        health.current = std::min(health.current, fighter_attribute(entity, &FighterAttributes::max_health));
    }

    ActorStore actors;
    entt::registry& registry;
    std::vector<entt::entity> player_entities;
    std::vector<Combatant> players, npcs, combatants;
    std::map<Combatant, ActiveNpc> active_npcs;
    std::map<Combatant, DormantNpc> dormant_npcs;
    EncounterStrength encounter_strength;
    Tick tick{};
    std::vector<CombatEvent> events, impacts;
    std::size_t last_npc_steps{}, last_movement_blockers_tested{};
    std::shared_ptr<const bt::Tree> npc_tree;
    std::vector<bt::VariableValue> npc_initial_variables;
    std::size_t npc_trace_capacity;
    std::optional<BuffDefinition> player_attack_buff;
    FighterDescription player_template, npc_template;
    std::unordered_map<Combatant, FighterDescription> npc_profiles;
    std::optional<ArenaBounds> bounds;
    MovementCollision collision;
    std::int32_t npc_detection_range;
    bool stream_npcs;
};

Arena::Arena(const ArenaConfig& config, std::uint32_t rate) : Arena(describe_arena(config, rate)) {
    rate_ = rate;
}

Arena::Arena(ArenaDescription description)
    : description_(std::move(description)), state_(std::make_unique<State>(description_)) {}

Arena::~Arena() = default;

std::vector<std::uint8_t> Arena::save_checkpoint() const {
    checkpoint::Writer writer(state_->stream_npcs ? streamed_checkpoint_bytes : checkpoint::max_bytes);
    writer.number<std::uint32_t>(1);
    writer.number(rate_);
    writer.flag(state_->stream_npcs);
    write_encounter_strength(writer, state_->encounter_strength);
    writer.number(state_->tick);
    writer.count(state_->last_npc_steps);
    writer.number(static_cast<std::uint64_t>(state_->last_movement_blockers_tested));
    writer.count(state_->players.size());
    writer.count(state_->npcs.size());
    for (const auto id : state_->npcs) {
        writer.number(static_cast<std::uint32_t>(id));
        const auto& npc = state_->active_npcs.at(id);
        writer.position(npc.spawn);
        write_encounter_strength(writer, npc.encounter);
    }
    writer.count(state_->dormant_npcs.size());
    for (const auto& [id, npc] : state_->dormant_npcs) {
        writer.number(static_cast<std::uint32_t>(id));
        writer.position(npc.position);
        writer.integer(npc.health);
        writer.number(npc.ready_tick);
        write_encounter_strength(writer, npc.encounter);
        writer.flag(npc.buffs != nullptr);
        if (npc.buffs) {
            // Dormant attributes advance only after this actor wakes again.
            writer.number(npc.buffs->tick_);
            npc.buffs->write_checkpoint(writer);
        }
    }
    for (const auto who : state_->combatants) {
        const auto entity = state_->entity_for(who);
        writer.flag(entity != entt::null);
        if (entity == entt::null) continue;
        const auto& [position, health, attack, buffs] = state_->registry.get<Position, Health, MeleeAttack, BuffSet>(entity);
        writer.position(position);
        writer.integer(health.current);
        writer.number(attack.windup_ticks);
        writer.number(attack.cooldown_ticks);
        writer.number(attack.ready_tick);
        writer.flag(attack.impact.has_value());
        if (attack.impact) {
            writer.number(attack.impact->tick);
            writer.number(static_cast<std::uint32_t>(attack.impact->target));
            writer.flag(attack.impact->confirmed_in_history);
        }
        if (is_npc(who)) {
            const auto& focus = state_->registry.get<Intent>(entity).target;
            writer.flag(focus.has_value());
            if (focus) writer.number(static_cast<std::uint32_t>(*focus));
        } else {
            const auto& intent = state_->registry.get<Intent>(entity);
            writer.integer(intent.attack_bonus);
            writer.integer(intent.defense_bonus);
        }
        buffs.write_checkpoint(writer);
    }
    for (const auto id : state_->npcs) {
        state_->active_npcs.at(id).behavior->write_checkpoint(writer);
    }
    writer.count(state_->events.size());
    for (const auto& event : state_->events) {
        writer.number(static_cast<std::uint8_t>(event.kind));
        writer.number(static_cast<std::uint32_t>(event.source));
        writer.number(static_cast<std::uint32_t>(event.target));
        writer.integer(event.damage);
    }
    return std::move(writer).finish();
}

void Arena::restore_checkpoint(std::span<const std::uint8_t> bytes) {
    using checkpoint::require;
    checkpoint::Reader reader(bytes, state_->stream_npcs ? streamed_checkpoint_bytes : checkpoint::max_bytes);
    require(reader.number<std::uint32_t>() == 1 && reader.number<std::uint32_t>() == rate_);
    require(reader.flag() == state_->stream_npcs);
    auto next = std::make_unique<State>(description_);
    next->npc_profiles = state_->npc_profiles;
    next->encounter_strength = read_encounter_strength(reader);
    require(next->stream_npcs || next->encounter_strength.world_level == 0);
    next->tick = reader.number<Tick>();
    require(next->tick < std::numeric_limits<Tick>::max() - std::numeric_limits<std::uint32_t>::max());
    next->actors.state_->tick = next->tick;
    next->last_npc_steps = reader.number<std::uint32_t>();
    const auto blocker_tests = reader.number<std::uint64_t>();
    require(blocker_tests <= std::numeric_limits<std::size_t>::max());
    next->last_movement_blockers_tested = static_cast<std::size_t>(blocker_tests);

    require(reader.count(next->players.size()) == next->players.size());
    const auto active = reader.count(reader.remaining() / active_npc_checkpoint_min_bytes);
    require(next->stream_npcs || active == next->npcs.size());
    const auto read_id = [&] { return static_cast<Combatant>(reader.number<std::uint32_t>()); };
    std::optional<Combatant> previous;
    for (std::uint32_t index = 0; index < active; ++index) {
        const auto id = read_id();
        const auto spawn = reader.position();
        const auto encounter = read_encounter_strength(reader);
        require(is_npc(id) && (!previous || *previous < id));
        if (next->stream_npcs) {
            auto fighter = next->npc_profile(id);
            fighter.spawn = spawn;
            next->add_npc(id, fighter, spawn);
            next->active_npcs.at(id).encounter = encounter;
        } else {
            require(next->npcs[index] == id && next->active_npcs.at(id).spawn == spawn && encounter.world_level == 0);
        }
        previous = id;
    }

    const auto dormant = reader.count(next->stream_npcs ? reader.remaining() / dormant_checkpoint_bytes : 0);
    previous.reset();
    std::optional<std::int32_t> default_maximum;
    for (std::uint32_t index = 0; index < dormant; ++index) {
        const auto id = read_id();
        const auto position = reader.position();
        const auto health = reader.integer();
        const auto ready = reader.number<Tick>();
        const auto encounter = read_encounter_strength(reader);
        require(is_npc(id) && (!previous || *previous < id) && !next->active_npcs.contains(id) &&
            position == next->in_bounds(position) && health >= 0);
        std::unique_ptr<BuffSet> buffs;
        const auto& profile = next->npc_profile(id);
        if (reader.flag()) {
            const auto frozen_at = reader.number<Tick>();
            require(frozen_at <= next->tick);
            buffs = std::make_unique<BuffSet>(next->actors.state_->catalog, profile.actor.attributes);
            buffs->read_checkpoint(reader, frozen_at);
            require(health <= std::get<std::int32_t>(buffs->effective(profile.max_health_attribute).value()));
        } else if (encounter.world_level != 0) {
            BuffSet scaled(next->actors.state_->catalog, profile.actor.attributes);
            const auto& name = profile.max_health_attribute;
            const auto bounds = next->actors.catalog().numeric_bounds(scaled.require_attribute(name)).value();
            const auto base = std::get<std::int32_t>(scaled.base(name).value());
            const auto maximum = scale_encounter_base(base, encounter.health_percent, bounds);
            require(health <= maximum);
        } else {
            std::optional<std::int32_t> custom_maximum;
            auto& maximum = &profile == &next->npc_template ? default_maximum : custom_maximum;
            if (!maximum) {
                BuffSet defaults(next->actors.state_->catalog, profile.actor.attributes);
                maximum = std::get<std::int32_t>(defaults.effective(profile.max_health_attribute).value());
            }
            require(health <= *maximum);
        }
        next->dormant_npcs.emplace(id, DormantNpc{position, health, ready, std::move(buffs), encounter});
        previous = id;
    }

    const auto event_id = [&] {
        const auto id = read_id();
        if (id == Combatant::external_projectile) {
            return id;
        }
        if (const auto slot = player_slot(id)) {
            require(*slot < next->players.size());
        } else {
            // A completed event can outlive residency of its streamed source or target.
            require(next->stream_npcs || next->active_npcs.contains(id));
        }
        return id;
    };
    for (const auto who : next->combatants) {
        const bool present = reader.flag();
        if (!is_npc(who)) {
            next->set_player_present(who, present);
        } else {
            require(present);
        }
        if (!present) continue;
        const auto entity = next->require_fighter(who);
        auto [position, health, attack, buffs] = next->registry.get<Position, Health, MeleeAttack, BuffSet>(entity);
        position = reader.position();
        require(position == next->in_bounds(position));
        health.current = reader.integer();
        attack.windup_ticks = reader.number<std::uint32_t>();
        attack.cooldown_ticks = reader.number<std::uint32_t>();
        attack.ready_tick = reader.number<Tick>();
        if (reader.flag()) {
            const auto impact = reader.number<Tick>();
            require(impact > next->tick && impact <= attack.ready_tick &&
                attack.ready_tick - impact == attack.cooldown_ticks && health.current > 0);
            const auto target = read_id();
            require(is_npc(who) != is_npc(target));
            attack.impact = AttackImpact{impact, target, reader.flag()};
        }
        if (is_npc(who)) {
            if (reader.flag()) {
                const auto target = read_id();
                require(!is_npc(target) && next->entity_for(target) != entt::null);
                next->registry.get<Intent>(entity).target = target;
            }
        } else {
            auto& intent = next->registry.get<Intent>(entity);
            intent.attack_bonus = reader.integer();
            intent.defense_bonus = reader.integer();
            require(intent.attack_bonus >= 0 && intent.attack_bonus <= 1000000 && intent.defense_bonus >= 0 && intent.defense_bonus <= 1000000);
        }
        buffs.read_checkpoint(reader, next->tick);
        require(health.current >= 0 && health.current <= next->fighter_attribute(entity, &FighterAttributes::max_health));
    }
    // The host installs the working set before restore. Validate actual fighter
    // locations against it after constructing the roster at its authored spawns.
    next->collision = state_->collision;
    for (const auto who : next->combatants) {
        const auto entity = next->entity_for(who);
        if (entity == entt::null) continue;
        require(!next->collision.contains(next->registry.get<Position>(entity)));
        const auto& impact = next->registry.get<MeleeAttack>(entity).impact;
        require(!impact || next->entity_for(impact->target) != entt::null);
    }
    for (const auto id : next->npcs) {
        next->active_npcs.at(id).behavior->read_checkpoint(reader, next->tick, next->stream_npcs);
    }
    const auto events = reader.count(reader.remaining() / combat_event_checkpoint_bytes);
    for (std::uint32_t i = 0; i < events; ++i) {
        const auto kind = reader.number<std::uint8_t>();
        require(kind <= static_cast<std::uint8_t>(CombatEventKind::defeated));
        const auto source = event_id();
        const auto target = event_id();
        const auto damage = reader.integer();
        require(damage >= 0 && is_npc(source) != is_npc(target) && target != Combatant::external_projectile);
        if (source == Combatant::external_projectile) {
            require(kind == static_cast<std::uint8_t>(CombatEventKind::attack_hit) ||
                kind == static_cast<std::uint8_t>(CombatEventKind::defeated));
        }
        next->events.push_back({static_cast<CombatEventKind>(kind), next->tick, source, target, damage});
    }
    require(reader.remaining() == 0);
    next->safe_zones = state_->safe_zones;
    state_ = std::move(next);
}

void Arena::step(PlayerInput input) {
    state_->step(std::span(&input, 1));
}

void Arena::step_players(const std::array<PlayerInput, 2>& inputs) {
    step_inputs(std::span(inputs));
}

void Arena::step_inputs(std::span<const PlayerInput> inputs) {
    if (inputs.size() != player_capacity()) {
        throw std::invalid_argument("Input count does not match the player capacity.");
    }
    state_->step(inputs);
}

std::size_t Arena::player_capacity() const noexcept {
    return state_->players.size();
}

void Arena::set_player_present(Combatant seat, bool present) {
    state_->set_player_present(seat, present);
}

void Arena::spawn_player(Combatant seat, const FighterConfig& config, std::optional<Position> position) {
    state_->spawn_player(seat, describe_fighter(config, rate_), position);
}

void Arena::restore_player_passage(Combatant seat, std::int32_t health, Tick melee_wait) {
    const auto entity = state_->player_entity(seat);
    if (entity == entt::null || health < 0 || melee_wait > std::numeric_limits<Tick>::max() - state_->tick) {
        throw std::invalid_argument("Invalid player passage vitals.");
    }
    auto& attack = state_->registry.get<MeleeAttack>(entity);
    attack.ready_tick = state_->tick + melee_wait;
    state_->registry.get<Health>(entity).current = std::min(health, state_->fighter_attribute(entity, &FighterAttributes::max_health));
}

std::int32_t Arena::recover_player(Combatant seat, std::int32_t amount) {
    const auto entity = state_->player_entity(seat);
    if (entity == entt::null || amount <= 0) {
        throw std::invalid_argument("Invalid player recovery.");
    }
    auto& health = state_->registry.get<Health>(entity).current;
    const auto maximum = state_->fighter_attribute(entity, &FighterAttributes::max_health);
    health = static_cast<std::int32_t>(std::min<std::int64_t>(maximum, std::int64_t{health} + amount));
    return health;
}

void Arena::set_npc_profile(Combatant id, const FighterConfig& config) {
    if (!state_->stream_npcs || !is_npc(id) || state_->tick != 0 ||
        state_->active_npcs.contains(id) || state_->dormant_npcs.contains(id)) {
        throw std::invalid_argument("NPC profiles must be set before simulation.");
    }
    state_->npc_profiles.insert_or_assign(id, describe_fighter(config, rate_));
}

void Arena::wake_npc(Combatant id, Position spawn) {
    state_->wake_npc(id, spawn);
}

bool Arena::sleep_npc(Combatant id) {
    return state_->sleep_npc(id);
}

void Arena::park_npc(Combatant id) {
    (void)state_->sleep_npc(id, true);
}

bool Arena::reset_npc(Combatant id, Position spawn, bool keep_awake, bool rebuild) {
    return state_->reset_npc(id, spawn, keep_awake, rebuild);
}

std::span<const Combatant> Arena::active_npcs() const noexcept {
    return state_->npcs;
}

std::size_t Arena::last_npc_steps() const noexcept {
    return state_->last_npc_steps;
}

std::size_t Arena::last_movement_blockers_tested() const noexcept {
    return state_->last_movement_blockers_tested;
}

void Arena::set_collision_blocks(std::span<const ArenaBounds> blocks, std::int32_t cell_size) {
    state_->collision.replace(blocks, cell_size);
}

void Arena::set_safe_zones(std::span<const ArenaSafeZone> zones) {
    if (std::ranges::any_of(zones, [](const auto& zone) { return zone.radius <= 0; })) {
        throw std::invalid_argument("Invalid safe zone radius.");
    }
    state_->safe_zones.assign(zones.begin(), zones.end());
}

void Arena::set_encounter_strength(EncounterStrength strength) {
    if (!state_->stream_npcs || !valid_encounter_strength(strength)) {
        throw std::invalid_argument("Invalid streamed encounter strength.");
    }
    state_->encounter_strength = strength;
    // Keep the idle guard's prospective stats visible for local attack
    // prediction. Only idle, resident guards can still change their stats.
    for (auto& [id, npc] : state_->active_npcs) {
        if (npc.encounter.world_level == 0) {
            state_->apply_encounter_strength(id, npc, strength);
        }
    }
}

std::uint32_t Arena::encounter_level(Combatant npc) const noexcept {
    const auto entry = state_->active_npcs.find(npc);
    return entry == state_->active_npcs.end() ? 0 : entry->second.encounter.world_level;
}

bool Arena::damage_npc(Combatant owner, Combatant target, std::int32_t damage) {
    return state_->damage_npc(owner, target, damage);
}

Position Arena::camp() const noexcept { return state_->player_template.spawn; }

std::optional<FighterSnapshot> Arena::fighter(Combatant who) const {
    if (state_->entity_for(who) == entt::null) {
        return std::nullopt;
    }
    return state_->fighter_snapshot(who);
}

ArenaSnapshot Arena::snapshot() const {
    return {state_->tick, fighter(Combatant::player).value_or(FighterSnapshot{}),
        fighter(Combatant::npc).value_or(FighterSnapshot{})};
}

Tick Arena::tick() const noexcept {
    return state_->tick;
}

BuffHandle Arena::apply_buff(Combatant target, BuffDefinition definition, BuffSource source) {
    const auto entity = state_->require_fighter(target);
    const auto handle = state_->registry.get<BuffSet>(entity).apply(std::move(definition), source);
    state_->clamp_health(entity);
    return handle;
}

bool Arena::remove_buff(Combatant target, BuffHandle handle) {
    const auto entity = state_->require_fighter(target);
    const bool removed = state_->registry.get<BuffSet>(entity).remove(handle);
    state_->clamp_health(entity);
    return removed;
}

std::size_t Arena::remove_buffs_from_source(Combatant target, BuffSource source) {
    const auto entity = state_->require_fighter(target);
    const auto removed = state_->registry.get<BuffSet>(entity).remove_source(source);
    state_->clamp_health(entity);
    return removed;
}

std::span<const BuffInstance> Arena::buffs(Combatant target) const {
    return state_->registry.get<BuffSet>(state_->require_fighter(target)).instances();
}

std::optional<AttributeValue> Arena::attribute(Combatant target, std::string_view name) const {
    return state_->registry.get<BuffSet>(state_->require_fighter(target)).effective(name);
}

const bt::Runner& Arena::npc_behavior() const {
    return *state_->active_npcs.at(Combatant::npc).behavior;
}

std::span<const CombatEvent> Arena::events() const noexcept {
    return state_->events;
}

} // namespace astra::sim
