#include <astra/sim/actors.hpp>

#include <cstdlib>
#include <iostream>
#include <limits>
#include <string>
#include <string_view>
#include <utility>

namespace {

using namespace astra::sim;

static_assert(attribute_protocol_version == 1, "The pre-release attribute protocol stays at version 1.");

void require(bool condition, std::string_view message) {
    if (!condition) {
        std::cerr << message << '\n';
        std::exit(EXIT_FAILURE);
    }
}

template<class Operation>
void require_attribute_error(Operation operation, AttributeErrorCode code, std::string_view attribute) {
    try {
        operation();
    } catch (const AttributeError& error) {
        require(error.code() == code && error.attribute() == attribute,
                "Attribute errors must identify the reason and field.");
        return;
    }
    require(false, "Expected an attribute error.");
}

void actors_consume_resolved_values() {
    AttributeCatalog catalog;
    const auto strength = catalog.register_attribute({"strength", AttributeType::integer, 0, 100});
    (void)catalog.register_attribute({"poison_resistance", AttributeType::integer, 0, 100});
    (void)catalog.register_attribute({"focus", AttributeType::integer, 0, 50});
    require_attribute_error([&] {
        (void)catalog.register_attribute({"strength", AttributeType::integer, 0, 100});
    }, AttributeErrorCode::duplicate_definition, "strength");
    require_attribute_error([&] {
        (void)catalog.register_attribute({"broken", AttributeType::integer, 2, 1});
    }, AttributeErrorCode::invalid_definition, "broken");

    ActorStore actors(catalog);
    const auto hero = actors.spawn({{{"focus", 7}, {"strength", 18}}});
    const auto monster = actors.spawn({{{"strength", 9}, {"poison_resistance", 60}}});
    const auto prop = actors.spawn({});
    require(hero != monster && actors.attributes(prop).attributes().empty(),
            "The same store must spawn distinct actors, including actors with no numeric attributes.");
    require(actors.attributes(hero).effective(strength) == AttributeValue{18} &&
                actors.attributes(hero).base("focus") == AttributeValue{7} &&
                !actors.attributes(hero).effective("poison_resistance"),
            "Actor fields and values must come from the instance description.");
    require(actors.attributes(monster).effective("strength") == AttributeValue{9} &&
                actors.attributes(monster).effective("poison_resistance") == AttributeValue{60} &&
                !actors.attributes(monster).effective("focus"),
            "Registered fields must remain optional for each actor.");
    require_attribute_error([&] { (void)actors.spawn({{{"focus", 7}, {"focus", 8}}}); },
                            AttributeErrorCode::duplicate_actor_attribute, "focus");
    require_attribute_error([&] { (void)actors.spawn({{{"focus", 51}}}); },
                            AttributeErrorCode::value_out_of_bounds, "focus");
    require_attribute_error([&] { (void)actors.spawn({{{"unregistered", 12}}}); },
                            AttributeErrorCode::unknown_attribute, "unregistered");

    const BuffDefinition power{
        .type = 1, .modifiers = {{"strength", 4}}, .duration_ticks = 3,
    };
    const auto handle = actors.apply_buff(monster, power, 5);
    auto mixed = power;
    mixed.modifiers.push_back({"focus", 8});
    require_attribute_error([&] { (void)actors.apply_buff(monster, mixed, 5); },
                            AttributeErrorCode::attribute_not_owned, "focus");
    require(actors.attributes(monster).effective("strength") == AttributeValue{13} &&
                actors.attributes(monster).instances().size() == 1 &&
                actors.attributes(monster).instances().front().handle == handle,
            "A missing field must reject the whole application without altering the existing buff.");
    mixed.modifiers.back().attribute = "unregistered";
    require_attribute_error([&] { (void)actors.apply_buff(hero, mixed, 5); },
                            AttributeErrorCode::unknown_attribute, "unregistered");
    require(actors.attributes(hero).effective("strength") == AttributeValue{18} &&
                actors.attributes(hero).instances().empty(),
            "A failed multi-field application must not modify fields processed before the error.");

    actors.set_base(monster, "strength", 11);
    require(actors.attributes(monster).effective("strength") == AttributeValue{15},
            "Updating a base value must preserve active buffs.");
    actors.advance_to(3);
    require(actors.attributes(monster).effective("strength") == AttributeValue{11} &&
                actors.attributes(monster).instances().empty(),
            "Expiration must return the field to its latest base.");
}

void late_spawn_uses_simulation_time() {
    ActorStore actors(AttributeCatalog({{"standing", AttributeType::integer, -100, 100}}));
    actors.advance_to(500);
    const auto from_save = actors.spawn({{{"standing", -10}}});
    (void)actors.apply_buff(from_save, {
        .type = 2, .modifiers = {{"standing", 0, 5'000}}, .duration_ticks = 2,
    }, 11);
    const auto& attributes = actors.attributes(from_save);
    require(attributes.effective("standing") == AttributeValue{-15} &&
                attributes.instances().front().expires_at == 502,
            "A loaded actor must use signed values and start at the store's current tick.");
    actors.advance_to(501);
    require(attributes.effective("standing") == AttributeValue{-15},
            "A timed buff must remain active before expiration.");
    actors.advance_to(502);
    require(attributes.effective("standing") == AttributeValue{-10},
            "A late-spawn buff must expire on the expected tick.");

    constexpr auto high = std::numeric_limits<std::int32_t>::max();
    (void)actors.apply_buff(from_save, {.type = 3, .modifiers = {{"standing", -high, high}}}, 11);
    require(attributes.effective("standing") == AttributeValue{-100},
            "Signed attribute arithmetic must clamp to catalog bounds.");
}

AttributeCatalog typed_catalog() {
    return AttributeCatalog({
        {.name = "attack_power", .type = AttributeType::decimal,
         .minimum = FixedPoint{0}, .maximum = FixedPoint{100'000}},
        {.name = "inventory_slots", .type = AttributeType::integer, .minimum = 0, .maximum = 100},
        {.name = "can_cast", .type = AttributeType::boolean},
        {.name = "display_name", .type = AttributeType::string},
    });
}

void typed_values_and_buffs() {
    ActorStore actors(typed_catalog());
    const auto hero = actors.spawn({{{"attack_power", FixedPoint{12'500}}, {"inventory_slots", 20},
                                     {"can_cast", true}, {"display_name", "Ranger"}}});
    const auto& stats = actors.attributes(hero);
    const BuffDefinition transformation{
        .type = 1,
        .modifiers = {
            {"attack_power", FixedPoint{750}, 1'000}, {"inventory_slots", 4},
            {.attribute = "can_cast", .set = false}, {.attribute = "display_name", .set = "Wolf"},
        },
        .duration_ticks = 2, .priority = 1,
    };
    (void)actors.apply_buff(hero, transformation, 1);

    require(stats.effective("attack_power") == AttributeValue{FixedPoint{14'575}} &&
                stats.effective("inventory_slots") == AttributeValue{24} &&
                stats.effective("can_cast") == AttributeValue{false} &&
                stats.effective("display_name") == AttributeValue{std::string("Wolf")},
            "A buff must modify every field using its registered type.");

    actors.set_base(hero, "display_name", "Scout");
    (void)actors.apply_buff(hero, {
        .type = 2, .modifiers = {{.attribute = "display_name", .set = ""}},
        .duration_ticks = 1, .exclusive_group = 4, .priority = 3,
    }, 2);
    (void)actors.apply_buff(hero, {
        .type = 3, .modifiers = {{.attribute = "display_name", .set = "Bear"}},
        .duration_ticks = 1, .priority = 3,
    }, 3);
    require(stats.effective("display_name") == AttributeValue{std::string{}},
            "Overrides must honor priority across groups and tie-break by handle. Empty strings are valid.");
    actors.advance_to(1);
    require(stats.effective("display_name") == AttributeValue{std::string("Wolf")},
            "When a winning override expires, the next active override must take effect.");
    actors.advance_to(2);
    require(stats.effective("display_name") == AttributeValue{std::string("Scout")} &&
                stats.effective("can_cast") == AttributeValue{true} &&
                stats.effective("attack_power") == AttributeValue{FixedPoint{12'500}},
            "Expiry must reveal the latest base and preserve each field's type.");
}

void reject_type_errors_atomically() {
    auto catalog = typed_catalog();
    require_attribute_error([&] {
        (void)catalog.register_attribute({.name = "untyped"});
    }, AttributeErrorCode::invalid_definition, "untyped");
    require_attribute_error([&] {
        (void)catalog.register_attribute({.name = "bad_decimal", .type = AttributeType::decimal, .minimum = 0});
    }, AttributeErrorCode::invalid_definition, "bad_decimal");
    require_attribute_error([&] {
        (void)catalog.register_attribute({.name = "bad_flag", .type = AttributeType::boolean, .maximum = 1});
    }, AttributeErrorCode::invalid_definition, "bad_flag");

    ActorStore actors(std::move(catalog));
    require_attribute_error([&] { (void)actors.spawn({{{"can_cast", 1}}}); },
                            AttributeErrorCode::type_mismatch, "can_cast");
    require_attribute_error([&] { (void)actors.spawn({{{"attack_power", FixedPoint{100'001}}}}); },
                            AttributeErrorCode::value_out_of_bounds, "attack_power");
    const auto hero = actors.spawn({{{"inventory_slots", 4}, {"attack_power", FixedPoint{9'000}},
                                     {"can_cast", false}, {"display_name", "Mage"}}});
    require_attribute_error([&] { actors.set_base(hero, "inventory_slots", false); },
                            AttributeErrorCode::type_mismatch, "inventory_slots");
    require_attribute_error([&] {
        (void)actors.apply_buff(hero, {.modifiers = {{"inventory_slots", 2}, {"attack_power", 1}}}, 1);
    }, AttributeErrorCode::type_mismatch, "attack_power");
    require_attribute_error([&] {
        (void)actors.apply_buff(hero, {.modifiers = {{.attribute = "can_cast", .basis_points = 100}}}, 1);
    }, AttributeErrorCode::invalid_modifier, "can_cast");
    require_attribute_error([&] {
        (void)actors.apply_buff(hero, {.modifiers = {{.attribute = "display_name", .set = true}}}, 1);
    }, AttributeErrorCode::type_mismatch, "display_name");
    const auto& stats = actors.attributes(hero);
    require(stats.effective("inventory_slots") == AttributeValue{4} && stats.instances().empty(),
            "Type errors must reject the whole application and preserve stored values.");
}

} // namespace

int main() {
    actors_consume_resolved_values();
    late_spawn_uses_simulation_time();
    typed_values_and_buffs();
    reject_type_errors_atomically();
    std::cout << "Astra actor data checks passed.\n";
}
