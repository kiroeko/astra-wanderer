#include <astra/sim/buffs.hpp>

#include "checkpoint.hpp"

#include <algorithm>
#include <limits>
#include <stdexcept>
#include <tuple>
#include <utility>

namespace astra::sim {
namespace {

constexpr std::int64_t percent_base = 10'000;

std::int64_t add_modifier(std::int64_t total, std::int32_t delta) noexcept {
    constexpr auto high = std::numeric_limits<std::int64_t>::max();
    constexpr auto low = std::numeric_limits<std::int64_t>::min();
    return delta > 0 ? std::min(total, high - delta) + delta
                     : std::max(total, low - delta) + delta;
}

std::int32_t scaled_value(std::int64_t flat, std::int64_t scale, NumericBounds bounds) noexcept {
    if (scale <= 0) {
        return std::clamp(std::int32_t{0}, bounds.minimum, bounds.maximum);
    }
    // Values beyond the int32 range can clamp before multiplication.
    constexpr auto product_limit = (std::int64_t{1} + std::numeric_limits<std::int32_t>::max()) * percent_base;
    const auto limit = product_limit / scale;
    if (flat > limit) {
        return bounds.maximum;
    }
    if (flat < -limit) {
        return bounds.minimum;
    }
    return static_cast<std::int32_t>(std::clamp<std::int64_t>(
        flat * scale / percent_base, bounds.minimum, bounds.maximum));
}

bool older_stack(const BuffInstance& first, const BuffInstance& second) noexcept {
    return std::tie(first.applied_at, first.handle) < std::tie(second.applied_at, second.handle);
}

bool higher_priority(const BuffInstance& first, const BuffInstance& second) noexcept {
    if (first.definition.priority != second.definition.priority) {
        return first.definition.priority > second.definition.priority;
    }
    return first.handle < second.handle;
}

} // namespace

void BuffSet::write_checkpoint(checkpoint::Writer& writer) const {
    writer.count(attributes_.size());
    for (const auto& attribute : attributes_) {
        writer.string(catalog_->definition(attribute.id).name);
        writer.value(attribute.base);
    }
    writer.number(next_handle_);
    writer.count(buffs_.size());
    for (const auto& buff : buffs_) {
        writer.number(buff.handle);
        writer.number(buff.source);
        writer.number(buff.applied_at);
        const auto& definition = buff.definition;
        writer.number(definition.type);
        writer.number(definition.duration_ticks.value_or(0));
        writer.number(definition.max_stacks);
        writer.number(definition.exclusive_group);
        writer.integer(definition.priority);
        writer.count(definition.modifiers.size());
        for (const auto& modifier : definition.modifiers) {
            writer.string(modifier.attribute);
            writer.integer(modifier.basis_points);
            writer.flag(modifier.flat.has_value());
            if (modifier.flat) writer.value(*modifier.flat);
            writer.flag(modifier.set.has_value());
            if (modifier.set) writer.value(*modifier.set);
        }
    }
}

void BuffSet::read_checkpoint(checkpoint::Reader& reader, Tick now) {
    using checkpoint::require;
    require(reader.count(attributes_.size()) == attributes_.size());
    for (auto& attribute : attributes_) {
        require(reader.string() == catalog_->definition(attribute.id).name);
        auto base = reader.value<AttributeValue>();
        catalog_->validate_base(attribute.id, base);
        attribute.base = std::move(base);
    }
    tick_ = now;
    next_handle_ = reader.number<BuffHandle>();
    const auto count = reader.count(reader.remaining() / 48);
    buffs_.clear();
    buffs_.reserve(count);
    std::vector<BuffHandle> handles;
    handles.reserve(count);
    for (std::uint32_t i = 0; i < count; ++i) {
        BuffInstance buff;
        buff.handle = reader.number<BuffHandle>();
        buff.source = reader.number<BuffSource>();
        buff.applied_at = reader.number<Tick>();
        require(buff.handle != 0 && (next_handle_ == 0 || buff.handle < next_handle_) && buff.applied_at <= now);
        handles.push_back(buff.handle);
        auto& definition = buff.definition;
        definition.type = reader.number<BuffType>();
        const auto duration = reader.number<std::uint32_t>();
        if (duration != 0) {
            require(duration <= std::numeric_limits<Tick>::max() - buff.applied_at);
            definition.duration_ticks = duration;
            buff.expires_at = buff.applied_at + duration;
            require(*buff.expires_at > now);
        }
        definition.max_stacks = reader.number<std::uint32_t>();
        require(definition.max_stacks != 0);
        definition.exclusive_group = reader.number<std::uint32_t>();
        definition.priority = reader.integer();
        const auto modifiers = reader.count(reader.remaining() / 10);
        for (std::uint32_t j = 0; j < modifiers; ++j) {
            AttributeModifier modifier{.attribute = reader.string()};
            modifier.basis_points = reader.integer();
            if (reader.flag()) modifier.flat = reader.value<AttributeValue>();
            if (reader.flag()) modifier.set = reader.value<AttributeValue>();
            const auto slot = require_slot(modifier.attribute);
            validate_modifier(attributes_[slot].id, modifier);
            buff.slots_.push_back(slot);
            definition.modifiers.push_back(std::move(modifier));
        }
        buffs_.push_back(std::move(buff));
    }
    std::ranges::sort(handles);
    require(std::ranges::adjacent_find(handles) == handles.end());
    recalculate();
}

BuffSet::BuffSet(std::shared_ptr<const AttributeCatalog> catalog, std::span<const NamedAttributeValue> initial)
    : catalog_(std::move(catalog)) {
    if (!catalog_) {
        throw std::invalid_argument("An attribute set requires a catalog.");
    }
    attributes_.reserve(initial.size());
    for (const auto& input : initial) {
        const auto id = catalog_->require(input.name);
        catalog_->validate_base(id, input.base);
        attributes_.push_back({id, input.base});
    }
    std::ranges::sort(attributes_, {}, &AttributeState::id);
    const auto duplicate = std::ranges::adjacent_find(attributes_, {}, &AttributeState::id);
    if (duplicate != attributes_.end()) {
        throw AttributeError(AttributeErrorCode::duplicate_actor_attribute, catalog_->definition(duplicate->id).name);
    }
    calculations_.resize(attributes_.size());
    recalculate();
}

void BuffSet::set_base(std::string_view name, AttributeValue value) {
    const auto slot = require_slot(name);
    auto& attribute = attributes_[slot];
    catalog_->validate_base(attribute.id, value);
    attribute.base = std::move(value);
    if (buffs_.empty()) {
        calculations_[slot].numeric_value = numeric_raw(attribute.base).value_or(0);
    } else {
        recalculate();
    }
}

std::optional<std::size_t> BuffSet::find_slot(AttributeId id) const noexcept {
    const auto found = std::ranges::lower_bound(attributes_, id, {}, &AttributeState::id);
    if (found == attributes_.end() || found->id != id) {
        return std::nullopt;
    }
    return static_cast<std::size_t>(found - attributes_.begin());
}

std::size_t BuffSet::require_slot(std::string_view name) const {
    if (const auto slot = find_slot(catalog_->require(name))) {
        return *slot;
    }
    throw AttributeError(AttributeErrorCode::attribute_not_owned, std::string(name));
}

AttributeId BuffSet::require_attribute(std::string_view name) const {
    return attributes_[require_slot(name)].id;
}

std::optional<AttributeValue> BuffSet::base(std::string_view name) const {
    const auto id = catalog_->find(name);
    const auto slot = id ? find_slot(*id) : std::nullopt;
    return slot ? std::optional(attributes_[*slot].base) : std::nullopt;
}

std::optional<AttributeValue> BuffSet::effective(std::string_view name) const {
    const auto id = catalog_->find(name);
    return id ? effective(*id) : std::nullopt;
}

std::optional<AttributeValue> BuffSet::effective(AttributeId id) const {
    const auto slot = find_slot(id);
    if (!slot) {
        return std::nullopt;
    }
    const auto& calculation = calculations_[*slot];
    if (const auto& replacement = calculation.replacement) {
        return *buffs_[replacement->buff].definition.modifiers[replacement->modifier].set;
    }

    const auto& base = attributes_[*slot].base;
    if (std::holds_alternative<std::int32_t>(base)) {
        return calculation.numeric_value;
    }
    if (std::holds_alternative<FixedPoint>(base)) {
        return FixedPoint{calculation.numeric_value};
    }
    return base;
}

void BuffSet::advance_to(Tick tick) {
    if (tick < tick_) {
        throw std::invalid_argument("Buff time cannot move backwards.");
    }
    tick_ = tick;
    if (next_expiration_ && *next_expiration_ <= tick) {
        std::erase_if(buffs_, [tick](const BuffInstance& buff) {
            return buff.expires_at && *buff.expires_at <= tick;
        });
        recalculate();
    }
}

void BuffSet::validate_modifier(AttributeId id, const AttributeModifier& modifier) const {
    const auto numeric = catalog_->numeric_bounds(id).has_value();
    if (modifier.set) {
        if (!numeric && !modifier.flat && modifier.basis_points == 0) {
            catalog_->validate_type(id, *modifier.set);
            return;
        }
    } else if (numeric) {
        if (modifier.flat) {
            catalog_->validate_type(id, *modifier.flat);
        }
        return;
    }
    throw AttributeError(AttributeErrorCode::invalid_modifier, modifier.attribute);
}

BuffHandle BuffSet::apply(BuffDefinition definition, BuffSource source) {
    if (definition.max_stacks == 0 || definition.duration_ticks == 0) {
        throw std::invalid_argument("Buff duration and stack limit must be positive when specified.");
    }
    BuffInstance application;
    application.slots_.reserve(definition.modifiers.size());
    for (const auto& modifier : definition.modifiers) {
        const auto slot = require_slot(modifier.attribute);
        validate_modifier(attributes_[slot].id, modifier);
        application.slots_.push_back(slot);
    }

    std::optional<Tick> expires_at;
    if (definition.duration_ticks) {
        if (*definition.duration_ticks > std::numeric_limits<Tick>::max() - tick_) {
            throw std::overflow_error("Buff expiration is outside the tick range.");
        }
        expires_at = tick_ + *definition.duration_ticks;
    }

    const auto same_buff = [type = definition.type, source](const BuffInstance& buff) {
        return buff.definition.type == type && buff.source == source;
    };
    const auto oldest_stack = [&]() {
        auto oldest = buffs_.end();
        for (auto buff = buffs_.begin(); buff != buffs_.end(); ++buff) {
            if (same_buff(*buff) && (oldest == buffs_.end() || older_stack(*buff, *oldest))) {
                oldest = buff;
            }
        }
        return oldest;
    };

    const auto limit = definition.max_stacks;
    application.source = source;
    application.definition = std::move(definition);
    application.applied_at = tick_;
    application.expires_at = expires_at;
    auto stack_count = static_cast<std::size_t>(std::ranges::count_if(buffs_, same_buff));
    BuffHandle handle;
    if (stack_count >= limit) {
        while (stack_count > limit) {
            buffs_.erase(oldest_stack());
            --stack_count;
        }
        auto refreshed = oldest_stack();
        handle = refreshed->handle;
        application.handle = handle;
        *refreshed = std::move(application);
    } else {
        if (next_handle_ == 0) {
            throw std::overflow_error("Buff handles exhausted.");
        }
        handle = next_handle_;
        application.handle = handle;
        buffs_.push_back(std::move(application));
        ++next_handle_;
    }

    recalculate();
    return handle;
}

bool BuffSet::remove(BuffHandle handle) noexcept {
    const auto removed = std::erase_if(buffs_, [handle](const BuffInstance& buff) { return buff.handle == handle; });
    if (removed) {
        recalculate();
    }
    return removed != 0;
}

std::size_t BuffSet::remove_source(BuffSource source) noexcept {
    const auto removed = std::erase_if(buffs_, [source](const BuffInstance& buff) { return buff.source == source; });
    if (removed) {
        recalculate();
    }
    return removed;
}

void BuffSet::recalculate() noexcept {
    std::ranges::sort(buffs_, [](const BuffInstance& first, const BuffInstance& second) {
        const auto& a = first.definition;
        const auto& b = second.definition;
        if (a.exclusive_group != b.exclusive_group) {
            return a.exclusive_group < b.exclusive_group;
        }
        return higher_priority(first, second);
    });

    for (std::size_t i = 0; i < attributes_.size(); ++i) {
        calculations_[i] = {numeric_raw(attributes_[i].base).value_or(0), percent_base};
    }

    std::uint32_t previous_group = 0;
    next_expiration_.reset();
    for (std::size_t index = 0; index < buffs_.size(); ++index) {
        auto& buff = buffs_[index];
        if (buff.expires_at && (!next_expiration_ || *buff.expires_at < *next_expiration_)) {
            next_expiration_ = buff.expires_at;
        }
        const auto group = buff.definition.exclusive_group;
        buff.effective = group == 0 || group != previous_group;
        previous_group = group;
        if (buff.effective) {
            for (std::size_t i = 0; i < buff.definition.modifiers.size(); ++i) {
                const auto& modifier = buff.definition.modifiers[i];
                auto& calculation = calculations_[buff.slots_[i]];
                if (modifier.set) {
                    const auto& current = calculation.replacement;
                    if (!current || higher_priority(buff, buffs_[current->buff])) {
                        calculation.replacement = Replacement{index, i};
                    }
                } else {
                    if (modifier.flat) {
                        calculation.flat = add_modifier(calculation.flat, *numeric_raw(*modifier.flat));
                    }
                    calculation.scale = add_modifier(calculation.scale, modifier.basis_points);
                }
            }
        }
    }

    for (std::size_t i = 0; i < attributes_.size(); ++i) {
        if (const auto bounds = catalog_->numeric_bounds(attributes_[i].id)) {
            auto& calculation = calculations_[i];
            calculation.numeric_value = scaled_value(calculation.flat, calculation.scale, *bounds);
        }
    }
}

} // namespace astra::sim
