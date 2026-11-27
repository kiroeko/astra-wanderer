#pragma once

#include <cstddef>
#include <cstdint>
#include <optional>
#include <stdexcept>
#include <string>
#include <string_view>
#include <variant>
#include <vector>

namespace astra::sim {

using AttributeId = std::size_t;

inline constexpr std::uint32_t attribute_protocol_version = 1;

enum class AttributeType : std::uint8_t {
    unspecified,
    integer,
    decimal,
    boolean,
    string,
};

struct FixedPoint {
    static constexpr std::int32_t scale = 1'000;
    std::int32_t raw{};

    bool operator==(const FixedPoint&) const = default;
};

using AttributeValue = std::variant<std::int32_t, FixedPoint, bool, std::string>;

// Whole units for integers and thousandths for decimals.
[[nodiscard]] std::optional<std::int32_t> numeric_raw(const AttributeValue& value) noexcept;

struct NumericBounds {
    std::int32_t minimum;
    std::int32_t maximum;
};

struct AttributeDefinition {
    std::string name;
    AttributeType type{AttributeType::unspecified};
    std::optional<AttributeValue> minimum{};
    std::optional<AttributeValue> maximum{};
};

struct NamedAttributeValue {
    std::string name;
    AttributeValue base{};
};

struct AttributeState {
    AttributeId id;
    AttributeValue base;
};

enum class AttributeErrorCode : std::uint8_t {
    invalid_definition,
    duplicate_definition,
    unknown_attribute,
    duplicate_actor_attribute,
    attribute_not_owned,
    value_out_of_bounds,
    type_mismatch,
    invalid_modifier,
};

class AttributeError : public std::invalid_argument {
public:
    AttributeError(AttributeErrorCode code, std::string attribute);

    [[nodiscard]] AttributeErrorCode code() const noexcept { return code_; }
    [[nodiscard]] const std::string& attribute() const noexcept { return attribute_; }

private:
    AttributeErrorCode code_;
    std::string attribute_;
};

// Names are the external identifiers. Numeric IDs are local to this catalog.
class AttributeCatalog {
public:
    AttributeCatalog() = default;
    explicit AttributeCatalog(std::vector<AttributeDefinition> definitions);

    [[nodiscard]] AttributeId register_attribute(AttributeDefinition definition);
    [[nodiscard]] std::optional<AttributeId> find(std::string_view name) const noexcept;
    [[nodiscard]] AttributeId require(std::string_view name) const;
    [[nodiscard]] const AttributeDefinition& definition(AttributeId id) const;
    [[nodiscard]] std::optional<NumericBounds> numeric_bounds(AttributeId id) const;
    void validate_type(AttributeId id, const AttributeValue& value) const;
    void validate_base(AttributeId id, const AttributeValue& value) const;

private:
    struct Entry {
        AttributeDefinition definition;
        std::optional<NumericBounds> bounds;
    };

    std::vector<Entry> entries_;
};

} // namespace astra::sim
