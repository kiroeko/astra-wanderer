#pragma once

#include <astra/sim/actors.hpp>

#include <entt/entity/registry.hpp>

namespace astra::sim {

struct ActorStore::State {
    explicit State(AttributeCatalog definitions);
    [[nodiscard]] entt::entity entity_for(ActorId actor) const;

    std::shared_ptr<const AttributeCatalog> catalog;
    entt::registry registry;
    Tick tick{};
};

} // namespace astra::sim
