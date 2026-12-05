#pragma once

#include <astra/sim/actors.hpp>
#include <astra/sim/behavior_tree.hpp>
#include <astra/sim/world_types.hpp>

#include <array>
#include <cstddef>
#include <cstdint>
#include <memory>
#include <optional>
#include <span>
#include <string>
#include <string_view>
#include <vector>

namespace astra::sim {

inline constexpr std::uint32_t ticks_per_second = 60;
inline constexpr std::int32_t units_per_tile = 1'000;

// Each axis is reduced to its sign. Positive x is right and positive z is down.
struct MoveDirection {
    std::int32_t x{};
    std::int32_t z{};
};

[[nodiscard]] Position step_move(
    Position position, MoveDirection direction, std::int32_t units_per_tick) noexcept;
[[nodiscard]] bool is_in_range(Position origin, Position target, std::int32_t radius) noexcept;

struct MeleeConfig {
    std::int32_t damage{10};
    std::int32_t range{units_per_tile};
    std::uint32_t windup_ticks{6};
    std::uint32_t cooldown_ticks{12};
};

struct FighterConfig {
    Position spawn{};
    std::int32_t move_units_per_tick{80};
    std::int32_t max_health{100};
    MeleeConfig melee{};
};

struct ArenaBounds {
    Position minimum;
    Position maximum;
};

struct ArenaSafeZone {
    Position center;
    std::int32_t radius;
};

[[nodiscard]] Position clip_movement(Position from, Position to, const ArenaBounds* bounds,
    std::span<const ArenaBounds> blockers) noexcept;

inline constexpr std::size_t arena_player_slot_limit = 192;
inline constexpr std::uint32_t arena_first_extra_npc_code = arena_player_slot_limit + 1;
inline constexpr std::size_t arena_max_npcs = 12;
inline constexpr BuffType arena_attack_buff_type = 1;

struct ArenaConfig {
    FighterConfig player{.max_health = 200};
    FighterConfig npc{
        .spawn = {3 * units_per_tile, 0},
        .move_units_per_tick = 50,
        .max_health = 50,
        .melee = {.damage = 8, .range = 900, .windup_ticks = 18, .cooldown_ticks = 24},
    };
    std::int32_t attack_buff_bonus{5};
    std::uint32_t attack_buff_duration_ticks{3 * ticks_per_second};
    std::size_t player_capacity{2};
    std::vector<FighterConfig> additional_npcs{};
    std::optional<ArenaBounds> bounds{};
    std::vector<ArenaBounds> blockers{};
    std::int32_t npc_detection_range{};
    bool stream_npcs{};
};

// The arena binds its combat rules to fields already owned by each actor.
struct FighterDescription {
    ActorDescription actor;
    Position spawn{};
    std::string max_health_attribute;
    std::string movement_attribute;
    std::string damage_attribute;
    std::string range_attribute;
    std::optional<std::int32_t> current_health{};
    std::uint32_t windup_ticks{6};
    std::uint32_t cooldown_ticks{12};
};

struct ArenaDescription {
    AttributeCatalog attributes;
    FighterDescription player;
    FighterDescription npc;
    std::optional<BuffDefinition> player_attack_buff{};
    std::optional<bt::TreeDescription> npc_behavior{};
    std::size_t npc_trace_capacity{};
    std::vector<bt::VariableValue> npc_initial_variables{};
    std::size_t player_capacity{2};
    std::vector<FighterDescription> additional_npcs{};
    std::optional<ArenaBounds> bounds{};
    std::vector<ArenaBounds> blockers{};
    std::int32_t npc_detection_range{};
    bool stream_npcs{};
};

enum class Combatant : std::uint32_t {
    player,
    npc,
    second_player,
    external_projectile = 0xffffffffu,
};

// Stable fighter codes reserve a range for authored NPCs independently of the
// number of player slots a room uses. The original arena's codes stay intact.
[[nodiscard]] constexpr Combatant player_combatant(std::size_t slot) noexcept {
    return static_cast<Combatant>(slot == 0 ? 0 : slot + 1);
}

[[nodiscard]] constexpr Combatant npc_combatant(std::size_t slot) noexcept {
    return slot == 0 ? Combatant::npc : static_cast<Combatant>(arena_first_extra_npc_code + (slot - 1));
}

struct MeleeAim {
    Combatant target;
    Position player_at_view_tick;
    Position target_at_view_tick;
};

struct PlayerInput {
    MoveDirection move{};
    bool attack{};
    bool activate_attack_buff{};
    std::optional<MeleeAim> historical_aim{};
    std::uint32_t move_percent{100};
    std::int32_t attack_bonus{};
    std::int32_t defense_bonus{};
};

enum class CombatEventKind : std::uint8_t {
    attack_started,
    attack_hit,
    attack_missed,
    defeated,
};

struct CombatEvent {
    CombatEventKind kind;
    Tick tick;
    Combatant source;
    Combatant target;
    std::int32_t damage{};

    bool operator==(const CombatEvent&) const = default;
};

struct FighterSnapshot {
    Position position;
    std::int32_t health;
    std::int32_t max_health;
    std::int32_t attack_damage;
    std::int32_t attack_range;
    // The impact tick marks the end of windup. An empty value means no attack is pending.
    std::optional<Tick> attack_impact_tick;
    Tick attack_ready_tick;
    std::uint32_t attack_windup_ticks;
    std::optional<Combatant> focus_target;

    bool operator==(const FighterSnapshot&) const = default;
};

struct ArenaSnapshot {
    Tick tick;
    FighterSnapshot player;
    FighterSnapshot npc;

    bool operator==(const ArenaSnapshot&) const = default;
};

// Applied to a streamed NPC once its first hostile action starts.
struct EncounterStrength {
    std::uint32_t world_level{};
    std::uint32_t health_percent{100};
    std::uint32_t damage_percent{100};
};

class Arena {
public:
    explicit Arena(const ArenaConfig& config = {}, std::uint32_t rate = ticks_per_second);
    explicit Arena(ArenaDescription description);
    ~Arena();

    Arena(const Arena&) = delete;
    Arena& operator=(const Arena&) = delete;

    void step(PlayerInput input = {});
    void step_players(const std::array<PlayerInput, 2>& inputs);
    void step_inputs(std::span<const PlayerInput> inputs);
    [[nodiscard]] std::size_t player_capacity() const noexcept;
    void set_player_present(Combatant seat, bool present);
    void spawn_player(Combatant seat, const FighterConfig& config, std::optional<Position> position);
    // Applies live vitals to a freshly admitted player on this arena's clock.
    void restore_player_passage(Combatant seat, std::int32_t health, Tick melee_wait);
    [[nodiscard]] std::int32_t recover_player(Combatant seat, std::int32_t health);
    void set_npc_profile(Combatant id, const FighterConfig& config);
    // The host supplies stable NPC IDs and authored spawns as each area becomes active.
    void wake_npc(Combatant id, Position spawn);
    // A pending melee impact keeps its source and target resident until it resolves.
    [[nodiscard]] bool sleep_npc(Combatant id);
    void park_npc(Combatant id);
    // Reset a streamed NPC. Rebuild also allows a living or absent incarnation.
    [[nodiscard]] bool reset_npc(Combatant id, Position spawn, bool keep_awake, bool rebuild);
    [[nodiscard]] std::span<const Combatant> active_npcs() const noexcept;
    [[nodiscard]] std::size_t last_npc_steps() const noexcept;
    [[nodiscard]] std::size_t last_movement_blockers_tested() const noexcept;
    void set_collision_blocks(std::span<const ArenaBounds> blocks, std::int32_t cell_size = 8'000);
    void set_safe_zones(std::span<const ArenaSafeZone> zones);
    void set_encounter_strength(EncounterStrength strength);
    [[nodiscard]] std::uint32_t encounter_level(Combatant npc) const noexcept;
    // Apply a server-resolved projectile hit after the melee step at the same tick.
    [[nodiscard]] bool damage_npc(Combatant owner, Combatant target, std::int32_t damage);
    [[nodiscard]] Position camp() const noexcept;
    [[nodiscard]] Tick tick() const noexcept;
    [[nodiscard]] std::optional<FighterSnapshot> fighter(Combatant who) const;
    [[nodiscard]] ArenaSnapshot snapshot() const;
    // Apply or remove effects at the arena's current tick, between steps.
    [[nodiscard]] BuffHandle apply_buff(Combatant target, BuffDefinition definition, BuffSource source);
    bool remove_buff(Combatant target, BuffHandle handle);
    std::size_t remove_buffs_from_source(Combatant target, BuffSource source);
    [[nodiscard]] std::span<const BuffInstance> buffs(Combatant target) const;
    [[nodiscard]] std::optional<AttributeValue> attribute(Combatant target, std::string_view name) const;
    [[nodiscard]] const bt::Runner& npc_behavior() const;

    // A private state image of a completed step. Restore requires the same arena configuration.
    [[nodiscard]] std::vector<std::uint8_t> save_checkpoint() const;
    void restore_checkpoint(std::span<const std::uint8_t> bytes);

    // The view remains valid until the next step or the arena's destruction.
    [[nodiscard]] std::span<const CombatEvent> events() const noexcept;

private:
    struct State;
    ArenaDescription description_;
    std::unique_ptr<State> state_;
    std::uint32_t rate_{ticks_per_second};
};

} // namespace astra::sim
