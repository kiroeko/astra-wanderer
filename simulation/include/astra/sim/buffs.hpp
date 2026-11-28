#pragma once

#include <astra/sim/attributes.hpp>
#include <astra/sim/tick.hpp>

#include <cstddef>
#include <cstdint>
#include <memory>
#include <optional>
#include <span>
#include <vector>

namespace astra::sim {

class Arena;
namespace checkpoint { class Writer; class Reader; }

struct AttributeModifier {
    std::string attribute;
    std::optional<AttributeValue> flat{};
    // 100 basis points equal a 1% change. Percent bonuses add together.
    std::int32_t basis_points{};
    // Boolean and string modifiers replace the base while active.
    std::optional<AttributeValue> set{};
};

using BuffType = std::uint32_t;
using BuffSource = std::uint64_t;
using BuffHandle = std::uint64_t;

struct BuffDefinition {
    BuffType type{};
    std::vector<AttributeModifier> modifiers;
    // A missing duration denotes a persistent buff.
    std::optional<std::uint32_t> duration_ticks{};
    // Stacks are counted per (type, source). Reapplying at the limit refreshes the oldest stack.
    std::uint32_t max_stacks{1};
    // A nonzero group admits one effective buff. Higher priority wins, then the older handle.
    std::uint32_t exclusive_group{};
    std::int32_t priority{};
};

struct BuffInstance {
    BuffHandle handle{};
    BuffSource source{};
    BuffDefinition definition;
    Tick applied_at{};
    std::optional<Tick> expires_at;
    bool effective{};

private:
    std::vector<std::size_t> slots_;

    friend class BuffSet;
};

class BuffSet {
public:
    BuffSet(std::shared_ptr<const AttributeCatalog> catalog, std::span<const NamedAttributeValue> initial);

    void set_base(std::string_view name, AttributeValue value);
    void advance_to(Tick tick);

    [[nodiscard]] BuffHandle apply(BuffDefinition definition, BuffSource source);
    bool remove(BuffHandle handle) noexcept;
    std::size_t remove_source(BuffSource source) noexcept;

    [[nodiscard]] AttributeId require_attribute(std::string_view name) const;
    [[nodiscard]] std::optional<AttributeValue> base(std::string_view name) const;
    [[nodiscard]] std::optional<AttributeValue> effective(std::string_view name) const;
    [[nodiscard]] std::optional<AttributeValue> effective(AttributeId id) const;
    [[nodiscard]] std::span<const AttributeState> attributes() const noexcept { return attributes_; }

    // Includes suppressed buffs, so callers can inspect their remaining duration.
    [[nodiscard]] std::span<const BuffInstance> instances() const noexcept { return buffs_; }

private:
    struct Replacement {
        std::size_t buff;
        std::size_t modifier;
    };

    struct Calculation {
        std::int64_t flat;
        std::int64_t scale;
        std::int32_t numeric_value{};
        std::optional<Replacement> replacement{};
    };

    [[nodiscard]] std::optional<std::size_t> find_slot(AttributeId id) const noexcept;
    [[nodiscard]] std::size_t require_slot(std::string_view name) const;
    void validate_modifier(AttributeId id, const AttributeModifier& modifier) const;
    void recalculate() noexcept;
    void write_checkpoint(checkpoint::Writer& writer) const;
    void read_checkpoint(checkpoint::Reader& reader, Tick now);

    std::shared_ptr<const AttributeCatalog> catalog_;
    std::vector<AttributeState> attributes_;
    std::vector<Calculation> calculations_;
    Tick tick_{};
    BuffHandle next_handle_{1};
    std::optional<Tick> next_expiration_;
    std::vector<BuffInstance> buffs_;

    friend class Arena;
};

} // namespace astra::sim
