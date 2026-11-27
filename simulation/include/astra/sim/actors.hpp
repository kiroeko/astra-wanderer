#pragma once

#include <astra/sim/buffs.hpp>
#include <astra/sim/world_types.hpp>

#include <cstdint>
#include <memory>
#include <span>
#include <string_view>
#include <vector>

namespace astra::sim {

// The host supplies a resolved character instance with a concrete base value for each owned field.
struct ActorDescription {
    std::vector<NamedAttributeValue> attributes;
};

class ActorStore {
public:
    explicit ActorStore(AttributeCatalog catalog);
    ~ActorStore();
    ActorStore(const ActorStore&) = delete;
    ActorStore& operator=(const ActorStore&) = delete;

    [[nodiscard]] ActorId spawn(const ActorDescription& description);
    [[nodiscard]] const AttributeCatalog& catalog() const noexcept;
    [[nodiscard]] const BuffSet& attributes(ActorId actor) const;
    void set_base(ActorId actor, std::string_view name, AttributeValue value);

    [[nodiscard]] BuffHandle apply_buff(ActorId actor, BuffDefinition definition, BuffSource source);
    bool remove_buff(ActorId actor, BuffHandle handle);
    std::size_t remove_buffs_from_source(ActorId actor, BuffSource source);
    void advance_to(Tick tick);

private:
    struct State;
    std::unique_ptr<State> state_;

    friend class Arena;
};

} // namespace astra::sim
