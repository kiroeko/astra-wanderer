#pragma once

#include "astra/sim/spatial.hpp"

#include <array>
#include <span>
#include <vector>

namespace astra::sim {

struct OctreeEntry {
    SpatialBox bounds;
    std::uint32_t id;
};

// A spatial index for a fixed set of authored volumes or a completed frame.
// Straddling entries stay at the common ancestor. Empty children are omitted.
class Octree {
public:
    Octree(SpatialBox root, std::span<const OctreeEntry> entries);
    // Returns the total matches so callers can retry with a larger buffer.
    [[nodiscard]] std::uint32_t query(SpatialBox bounds, std::span<std::uint32_t> output) const noexcept;

private:
    struct Node {
        SpatialBox bounds;
        std::array<std::uint32_t, 8> children{};
        std::uint32_t begin{}, count{};
    };
    std::uint32_t build(SpatialBox bounds, std::span<const OctreeEntry> entries, int depth);
    void query_node(std::uint32_t index, SpatialBox bounds, std::span<std::uint32_t> output,
                    std::uint32_t& count) const noexcept;

    std::vector<Node> nodes_;
    std::vector<OctreeEntry> entries_;
};

} // namespace astra::sim
