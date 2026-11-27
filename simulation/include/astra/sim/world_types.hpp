#pragma once

#include <cstdint>

namespace astra::sim {

// Runtime handles are scoped to a single actor store.
enum class ActorId : std::uint32_t {};

struct Position {
    std::int32_t x{};
    std::int32_t z{};

    bool operator==(const Position&) const = default;
};

} // namespace astra::sim
