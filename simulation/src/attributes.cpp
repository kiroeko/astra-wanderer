#include <astra/sim/attributes.hpp>

#include <limits>
#include <utility>

namespace astra::sim {
namespace {

std::string_view error_message(AttributeErrorCode code) noexcept {
    switch (code) {
    case AttributeErrorCode::invalid_definition:
        return "Invalid attribute definition: ";
    case AttributeErrorCode::duplicate_definition:
        return "Duplicate attribute definition: ";
    case AttributeErrorCode::unknown_attribute:
        return "Unknown attribute: ";
    case AttributeErrorCode::duplicate_actor_attribute:
        return "Duplicate actor attribute: ";
    case AttributeErrorCode::attribute_not_owned:
        return "Actor does not own attribute: ";
    case AttributeErrorCode::value_out_of_bounds:
        return "Value outside bounds for attribute: ";
    case AttributeErrorCode::type_mismatch:
        return "Value does not match the registered type of attribute: ";
    case AttributeErrorCode::invalid_modifier:
        return "Invalid modifier for attribute: ";
    }
    return "Invalid attribute: ";
}

bool matches_type(AttributeType type, const AttributeValue& value) noexcept {
    switch (type) {
    case AttributeType::integer:
        return std::holds_alternative<std::int32_t>(value);
    case AttributeType::decimal:
        return std::holds_alternative<FixedPoint>(value);
    case AttributeType::boolean:
        return std::holds_alternative<bool>(value);
    case AttributeType::string:
        return std::holds_alternative<std::string>(value);
    case AttributeType::unspecified:
        return false;
    }
    return false;
}

} // namespace

std::optional<std::int32_t> numeric_raw(const AttributeValue& value) noexcept {
    if (const auto* integer = std::get_if<std::int32_t>(&value)) {
        return *integer;
    }
    if (const auto* decimal = std::get_if<FixedPoint>(&value)) {
        return decimal->raw;
    }
    return std::nullopt;
}

AttributeError::AttributeError(AttributeErrorCode code, std::string attribute)
    : std::invalid_argument(std::string(error_message(code)) + attribute),
      code_(code), attribute_(std::move(attribute)) {}

AttributeCatalog::AttributeCatalog(std::vector<AttributeDefinition> definitions) {
    entries_.reserve(definitions.size());
    for (auto& definition : definitions) {
        (void)register_attribute(std::move(definition));
    }
}

AttributeId AttributeCatalog::register_attribute(AttributeDefinition definition) {
    if (definition.name.empty()) {
        throw AttributeError(AttributeErrorCode::invalid_definition, definition.name);
    }
    if (find(definition.name)) {
        throw AttributeError(AttributeErrorCode::duplicate_definition, definition.name);
    }

    std::optional<NumericBounds> bounds;
    switch (definition.type) {
    case AttributeType::integer:
    case AttributeType::decimal: {
        const auto read_bound = [&](const std::optional<AttributeValue>& value, std::int32_t fallback) {
            if (!value) {
                return fallback;
            }
            if (!matches_type(definition.type, *value)) {
                throw AttributeError(AttributeErrorCode::invalid_definition, definition.name);
            }
            return *numeric_raw(*value);
        };
        bounds = NumericBounds{
            read_bound(definition.minimum, std::numeric_limits<std::int32_t>::min()),
            read_bound(definition.maximum, std::numeric_limits<std::int32_t>::max()),
        };
        if (bounds->minimum > bounds->maximum) {
            throw AttributeError(AttributeErrorCode::invalid_definition, definition.name);
        }
        break;
    }
    case AttributeType::boolean:
    case AttributeType::string:
        if (definition.minimum || definition.maximum) {
            throw AttributeError(AttributeErrorCode::invalid_definition, definition.name);
        }
        break;
    default:
        throw AttributeError(AttributeErrorCode::invalid_definition, definition.name);
    }

    const AttributeId id = entries_.size();
    entries_.push_back({std::move(definition), bounds});
    return id;
}

std::optional<AttributeId> AttributeCatalog::find(std::string_view name) const noexcept {
    for (AttributeId id = 0; id < entries_.size(); ++id) {
        if (entries_[id].definition.name == name) {
            return id;
        }
    }
    return std::nullopt;
}

AttributeId AttributeCatalog::require(std::string_view name) const {
    if (const auto id = find(name)) {
        return *id;
    }
    throw AttributeError(AttributeErrorCode::unknown_attribute, std::string(name));
}

const AttributeDefinition& AttributeCatalog::definition(AttributeId id) const {
    return entries_.at(id).definition;
}

std::optional<NumericBounds> AttributeCatalog::numeric_bounds(AttributeId id) const {
    return entries_.at(id).bounds;
}

void AttributeCatalog::validate_type(AttributeId id, const AttributeValue& value) const {
    const auto& definition = this->definition(id);
    if (!matches_type(definition.type, value)) {
        throw AttributeError(AttributeErrorCode::type_mismatch, definition.name);
    }
}

void AttributeCatalog::validate_base(AttributeId id, const AttributeValue& value) const {
    validate_type(id, value);
    if (const auto bounds = numeric_bounds(id)) {
        const auto raw = *numeric_raw(value);
        if (raw < bounds->minimum || raw > bounds->maximum) {
            throw AttributeError(AttributeErrorCode::value_out_of_bounds, definition(id).name);
        }
    }
}

} // namespace astra::sim
