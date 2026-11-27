#include <astra/sim/buffs.hpp>

#include <algorithm>
#include <cstdlib>
#include <iostream>
#include <limits>
#include <string_view>

namespace {

using namespace astra::sim;

void require(bool condition, std::string_view message) {
    if (!condition) {
        std::cerr << message << '\n';
        std::exit(EXIT_FAILURE);
    }
}

BuffSet combat_attributes() {
    const auto catalog = std::make_shared<const AttributeCatalog>(std::vector<AttributeDefinition>{
        {.name = "max_health", .type = AttributeType::integer, .minimum = 1},
        {.name = "move_speed", .type = AttributeType::integer, .minimum = 0},
        {.name = "attack_damage", .type = AttributeType::integer, .minimum = 0},
        {.name = "attack_range", .type = AttributeType::integer, .minimum = 0},
    });
    const NamedAttributeValue initial[]{
        {"max_health", 100}, {"move_speed", 80}, {"attack_damage", 10}, {"attack_range", 1'000},
    };
    return BuffSet(catalog, initial);
}

void recalculate_from_base() {
    auto buffs = combat_attributes();
    const auto equipment = buffs.apply({
        .type = 1,
        .modifiers = {{"max_health", 20}, {"attack_damage", 5}},
    }, 10);
    (void)buffs.apply({
        .type = 2,
        .modifiers = {{"attack_damage", 0, 2'500}, {"move_speed", 0, -2'500}},
        .duration_ticks = 3,
    }, 20);
    (void)buffs.apply({.type = 3, .modifiers = {{"attack_damage", 0, 2'500}}, .duration_ticks = 3}, 30);

    require(buffs.effective("max_health") == AttributeValue{120} &&
                buffs.effective("move_speed") == AttributeValue{60} &&
                buffs.effective("attack_damage") == AttributeValue{22} &&
                buffs.effective("attack_range") == AttributeValue{1'000},
            "Sum percent modifiers after applying flat modifiers.");
    buffs.set_base("attack_damage", 20);
    require(buffs.effective("attack_damage") == AttributeValue{37},
            "A base-stat change must recalculate active bonuses.");
    require(buffs.remove_source(10) == 1 && !buffs.remove(equipment), "Removing a source must revoke its buff handles.");
    require(buffs.effective("attack_damage") == AttributeValue{30},
            "Removing one buff must preserve the remaining bonuses.");

    buffs.advance_to(2);
    require(buffs.effective("attack_damage") == AttributeValue{30},
            "Timed buffs must stay active until their expiration tick.");
    buffs.advance_to(3);
    require(buffs.effective("attack_damage") == AttributeValue{20} &&
                buffs.effective("move_speed") == AttributeValue{80} && buffs.instances().empty(),
            "Expiration must restore unmodified base stats.");
}

void stacking_and_refresh() {
    auto buffs = combat_attributes();
    BuffDefinition rage{
        .type = 1, .modifiers = {{"attack_damage", 2}}, .duration_ticks = 3, .max_stacks = 2,
    };

    buffs.advance_to(1);
    const auto first = buffs.apply(rage, 10);
    buffs.advance_to(2);
    const auto second = buffs.apply(rage, 10);
    buffs.advance_to(3);
    require(first != second && buffs.apply(rage, 10) == first, "At the stack limit, refresh the oldest stack.");
    require(buffs.effective("attack_damage") == AttributeValue{14} && buffs.instances().size() == 2,
            "Stack limits must hold.");
    const auto another_source = buffs.apply(rage, 11);
    require(another_source != first && buffs.effective("attack_damage") == AttributeValue{16},
            "Each source must have its own stack count.");

    buffs.advance_to(5);
    require(buffs.effective("attack_damage") == AttributeValue{14} && !buffs.remove(second),
            "Each stack expires independently.");
    require(buffs.remove_source(11) == 1 && buffs.effective("attack_damage") == AttributeValue{12},
            "Source removal must leave unrelated stacks.");
    buffs.advance_to(6);
    require(buffs.effective("attack_damage") == AttributeValue{10}, "Refreshing must extend the stack's expiry.");

    rage.max_stacks = 1;
    const auto single = buffs.apply(rage, 10);
    require(buffs.apply(rage, 10) == single && buffs.instances().size() == 1, "A single-stack buff must refresh in place.");
}

void exclusive_priority_and_restoration() {
    auto buffs = combat_attributes();
    const auto weak = buffs.apply({
        .type = 1, .modifiers = {{"move_speed", -20}}, .exclusive_group = 1, .priority = 1,
    }, 1);
    const auto strong = buffs.apply({
        .type = 2, .modifiers = {{"move_speed", -50}},
        .duration_ticks = 2, .exclusive_group = 1, .priority = 2,
    }, 2);
    const auto equal_priority = buffs.apply({
        .type = 3, .modifiers = {{"move_speed", -40}}, .exclusive_group = 1, .priority = 2,
    }, 3);

    require(buffs.instances().size() == 3 && buffs.effective("move_speed") == AttributeValue{30},
            "Exclusive groups must prefer higher priority and break ties by the oldest handle.");
    require(std::ranges::count_if(buffs.instances(), &BuffInstance::effective) == 1,
            "Suppressed buffs must stay present with their effect disabled.");
    buffs.advance_to(2);
    require(!buffs.remove(strong) && buffs.effective("move_speed") == AttributeValue{40},
            "Expiry must reactivate the next effect in an exclusive group.");
    require(buffs.remove(equal_priority) && buffs.effective("move_speed") == AttributeValue{60},
            "Removal must restore a weaker effect without changing its definition.");
    require(buffs.remove(weak) && buffs.effective("move_speed") == AttributeValue{80},
            "The last removal must restore the base.");
}

void bounded_attributes() {
    constexpr auto high = std::numeric_limits<std::int32_t>::max();
    auto buffs = combat_attributes();
    (void)buffs.apply({.type = 1, .modifiers = {{"attack_damage", high, high}}}, 1);
    (void)buffs.apply({.type = 2, .modifiers = {{"max_health", -high}, {"attack_range", 0, -10'000}}}, 2);

    require(buffs.effective("attack_damage") == AttributeValue{high}, "Oversized stat products must saturate.");
    require(buffs.effective("max_health") == AttributeValue{1} &&
                buffs.effective("attack_range") == AttributeValue{0},
            "Max health stays positive and other stats stay nonnegative.");
}

void decimal_rounding_and_bounds() {
    const auto catalog = std::make_shared<const AttributeCatalog>(std::vector<AttributeDefinition>{
        {.name = "accuracy", .type = AttributeType::decimal,
         .minimum = FixedPoint{-2'000}, .maximum = FixedPoint{2'000}},
    });
    const NamedAttributeValue initial[]{{"accuracy", FixedPoint{-1}}};
    BuffSet buffs(catalog, initial);
    (void)buffs.apply({.type = 1, .modifiers = {{.attribute = "accuracy", .basis_points = 5'000}}}, 1);
    require(buffs.effective("accuracy") == AttributeValue{FixedPoint{-1}},
            "Decimals must truncate toward zero at the thousandth without requiring a flat modifier.");

    constexpr auto high = std::numeric_limits<std::int32_t>::max();
    (void)buffs.apply({.type = 2, .modifiers = {{"accuracy", FixedPoint{high}, high}}}, 2);
    require(buffs.effective("accuracy") == AttributeValue{FixedPoint{2'000}},
            "Large decimal adjustments must clamp in fixed-point units.");
}

} // namespace

int main() {
    recalculate_from_base();
    stacking_and_refresh();
    exclusive_priority_and_restoration();
    bounded_attributes();
    decimal_rounding_and_bounds();
    std::cout << "Astra buff checks passed.\n";
}
