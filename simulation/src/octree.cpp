#include "astra/sim/octree.hpp"

#include <algorithm>
#include <numeric>
#include <stdexcept>

namespace astra::sim {
namespace {

bool valid(SpatialBox box) noexcept {
    return box.min.x <= box.max.x && box.min.y <= box.max.y && box.min.z <= box.max.z;
}

bool contains(SpatialBox root, SpatialBox box) noexcept {
    return box.min.x >= root.min.x && box.max.x <= root.max.x &&
           box.min.y >= root.min.y && box.max.y <= root.max.y &&
           box.min.z >= root.min.z && box.max.z <= root.max.z;
}

bool intersects(SpatialBox a, SpatialBox b) noexcept {
    return a.min.x <= b.max.x && a.max.x >= b.min.x &&
           a.min.y <= b.max.y && a.max.y >= b.min.y &&
           a.min.z <= b.max.z && a.max.z >= b.min.z;
}

int side(std::int32_t min, std::int32_t max, std::int32_t center) noexcept {
    if (max <= center) return 0;
    return min > center ? 1 : -1;
}

void cut(std::int32_t& min, std::int32_t& max, std::int32_t center, bool upper) noexcept {
    if (upper) min = center + 1;
    else max = center;
}

} // namespace

Octree::Octree(SpatialBox root, std::span<const OctreeEntry> entries) {
    if (!valid(root) || entries.size() > 1'000'000 || std::ranges::any_of(entries, [root](auto& entry) {
            return !valid(entry.bounds) || !contains(root, entry.bounds);
        })) {
        throw std::invalid_argument("Invalid octree bounds or entries.");
    }
    entries_.reserve(entries.size());
    nodes_.reserve(entries.size() / 8 + 1);
    build(root, entries, 0);
}

std::uint32_t Octree::build(SpatialBox bounds, std::span<const OctreeEntry> entries, int depth) {
    const auto index = static_cast<std::uint32_t>(nodes_.size());
    const auto begin = static_cast<std::uint32_t>(entries_.size());
    nodes_.push_back(Node{.bounds = bounds, .begin = begin});
    if (entries.size() <= 8 || depth == 16 ||
        bounds.min.x == bounds.max.x || bounds.min.y == bounds.max.y || bounds.min.z == bounds.max.z) {
        entries_.insert(entries_.end(), entries.begin(), entries.end());
        nodes_[index].count = static_cast<std::uint32_t>(entries.size());
        return index;
    }

    const auto center = SpatialPoint{std::midpoint(bounds.min.x, bounds.max.x),
        std::midpoint(bounds.min.y, bounds.max.y), std::midpoint(bounds.min.z, bounds.max.z)};
    std::array<std::vector<OctreeEntry>, 8> children;
    for (const auto& entry : entries) {
        const int x = side(entry.bounds.min.x, entry.bounds.max.x, center.x);
        const int y = side(entry.bounds.min.y, entry.bounds.max.y, center.y);
        const int z = side(entry.bounds.min.z, entry.bounds.max.z, center.z);
        if (x < 0 || y < 0 || z < 0) {
            entries_.push_back(entry);
        } else {
            children[x | y << 1 | z << 2].push_back(entry);
        }
    }
    nodes_[index].count = static_cast<std::uint32_t>(entries_.size()) - begin;
    for (int i = 0; i < 8; ++i) {
        if (children[i].empty()) continue;
        auto next = bounds;
        cut(next.min.x, next.max.x, center.x, (i & 1) != 0);
        cut(next.min.y, next.max.y, center.y, (i & 2) != 0);
        cut(next.min.z, next.max.z, center.z, (i & 4) != 0);
        nodes_[index].children[i] = build(next, children[i], depth + 1);
    }
    return index;
}

std::uint32_t Octree::query(SpatialBox bounds, std::span<std::uint32_t> output) const noexcept {
    std::uint32_t count = 0;
    if (valid(bounds)) query_node(0, bounds, output, count);
    return count;
}

void Octree::query_node(std::uint32_t index, SpatialBox bounds, std::span<std::uint32_t> output,
                        std::uint32_t& count) const noexcept {
    const auto& node = nodes_[index];
    if (!intersects(node.bounds, bounds)) return;
    for (const auto& entry : std::span(entries_).subspan(node.begin, node.count)) {
        if (!intersects(entry.bounds, bounds)) continue;
        if (count < output.size()) output[count] = entry.id;
        ++count;
    }
    for (auto child : node.children) {
        if (child != 0) query_node(child, bounds, output, count);
    }
}

} // namespace astra::sim
