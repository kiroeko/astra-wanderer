#include "actor_store_state.hpp"

#include <stdexcept>
#include <utility>

namespace astra::sim {

ActorStore::State::State(AttributeCatalog definitions)
    : catalog(std::make_shared<const AttributeCatalog>(std::move(definitions))) {}

entt::entity ActorStore::State::entity_for(ActorId actor) const {
    const auto entity = static_cast<entt::entity>(actor);
    if (!registry.valid(entity) || !registry.all_of<BuffSet>(entity)) {
        throw std::out_of_range("Unknown actor.");
    }
    return entity;
}

ActorStore::ActorStore(AttributeCatalog catalog) : state_(std::make_unique<State>(std::move(catalog))) {}

ActorStore::~ActorStore() = default;

ActorId ActorStore::spawn(const ActorDescription& description) {
    BuffSet attributes(state_->catalog, description.attributes);
    attributes.advance_to(state_->tick);

    const auto entity = state_->registry.create();
    try {
        state_->registry.emplace<BuffSet>(entity, std::move(attributes));
    } catch (...) {
        state_->registry.destroy(entity);
        throw;
    }
    return static_cast<ActorId>(entity);
}

const AttributeCatalog& ActorStore::catalog() const noexcept {
    return *state_->catalog;
}

const BuffSet& ActorStore::attributes(ActorId actor) const {
    return state_->registry.get<BuffSet>(state_->entity_for(actor));
}

void ActorStore::set_base(ActorId actor, std::string_view name, AttributeValue value) {
    state_->registry.get<BuffSet>(state_->entity_for(actor)).set_base(name, std::move(value));
}

BuffHandle ActorStore::apply_buff(ActorId actor, BuffDefinition definition, BuffSource source) {
    auto& attributes = state_->registry.get<BuffSet>(state_->entity_for(actor));
    return attributes.apply(std::move(definition), source);
}

bool ActorStore::remove_buff(ActorId actor, BuffHandle handle) {
    return state_->registry.get<BuffSet>(state_->entity_for(actor)).remove(handle);
}

std::size_t ActorStore::remove_buffs_from_source(ActorId actor, BuffSource source) {
    return state_->registry.get<BuffSet>(state_->entity_for(actor)).remove_source(source);
}

void ActorStore::advance_to(Tick tick) {
    if (tick < state_->tick) {
        throw std::invalid_argument("Actor time cannot move backwards.");
    }
    for (auto [entity, attributes] : state_->registry.view<BuffSet>().each()) {
        attributes.advance_to(tick);
    }
    state_->tick = tick;
}

} // namespace astra::sim
