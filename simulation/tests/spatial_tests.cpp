#include "astra/sim/spatial.hpp"
#include "astra/sim/octree.hpp"

#include <algorithm>
#include <array>
#include <chrono>
#include <cstring>
#include <cstdlib>
#include <iostream>
#include <vector>

using namespace astra::sim;

namespace {

bool overlaps(SpatialBox a, SpatialBox b) {
    return a.min.x <= b.max.x && a.max.x >= b.min.x &&
           a.min.y <= b.max.y && a.max.y >= b.min.y &&
           a.min.z <= b.max.z && a.max.z >= b.min.z;
}

bool exercise_octree(bool benchmark) {
    constexpr auto root = SpatialBox{{-32768, -32768, -32768}, {32767, 32767, 32767}};
    std::vector<OctreeEntry> entries{{{{-700, -60, -700}, {700, 60, 700}}, 0}};
    for (int x = -16; x < 16; ++x) {
        for (int y = -16; y < 16; ++y) {
            for (int z = -16; z < 16; ++z) {
                const auto corner = SpatialPoint{x * 2048 + 30, y * 2048 + 30, z * 2048 + 30};
                entries.push_back({{corner, {corner.x + 578, corner.y + 630, corner.z + 470}},
                    static_cast<std::uint32_t>(entries.size())});
            }
        }
    }
    const auto tree = Octree(root, entries);
    std::vector<SpatialBox> queries;
    for (int i = 0; i < 128; ++i) {
        const auto center = (i * 6571 % 64000) - 32000;
        queries.push_back({{center - 1300, center / 2 - 1450, -3400}, {center + 1300, center / 2 + 1450, 2400}});
    }
    queries.push_back({{0, 0, 0}, {0, 0, 0}});
    std::array<std::uint32_t, 128> buffer{};
    for (const auto query : queries) {
        std::vector<std::uint32_t> want;
        for (const auto& entry : entries) if (overlaps(query, entry.bounds)) want.push_back(entry.id);
        const auto count = tree.query(query, buffer);
        if (count != want.size() || count > buffer.size() || tree.query(query, {}) != count) return false;
        auto got = std::span(buffer).first(count);
        std::ranges::sort(got);
        if (!std::ranges::equal(got, want)) return false;
    }

    if (benchmark) {
        const auto measure = [&](auto query) {
            using namespace std::chrono;
            constexpr int rounds = 50;
            size_t matches = 0;
            const auto start = steady_clock::now();
            for (int round = 0; round < rounds; ++round) {
                for (auto box : queries) matches += query(box);
            }
            const auto micros = duration<double, std::micro>(steady_clock::now() - start).count();
            return std::pair{micros / (rounds * queries.size()), matches};
        };
        const auto indexed = measure([&](auto box) { return tree.query(box, buffer); });
        const auto linear = measure([&](auto box) {
            return std::ranges::count_if(entries, [box](const auto& entry) { return overlaps(box, entry.bounds); });
        });
        std::cout << "AABBs=" << entries.size() << ", octree=" << indexed.first << " us/query"
                  << ", linear=" << linear.first << " us/query, matches=" << indexed.second << '\n';
        if (indexed.second != linear.second) return false;
    }
    return true;
}

} // namespace

int main(int argc, char** argv) {
    if (!exercise_octree(argc == 2 && std::strcmp(argv[1], "--benchmark") == 0)) return EXIT_FAILURE;
    constexpr auto player = Cylinder{350, 1750};
    constexpr auto vault = SpatialBox{{-200, -2000, -1200}, {200, 2500, 1200}};
    if (!cylinder_crosses_region({-4000, 200, 0}, {4000, 200, 0}, player, vault)) return EXIT_FAILURE;
    if (!cylinder_crosses_region({0, 4000, 0}, {0, 0, 0}, player, vault)) return EXIT_FAILURE;
    if (cylinder_crosses_region({-4000, 2600, 0}, {4000, 2600, 0}, player, vault)) return EXIT_FAILURE;
    if (cylinder_crosses_region({-4000, 0, 1550}, {4000, 0, 1550}, player, vault)) return EXIT_FAILURE;
    if (cylinder_crosses_region({-4000, 0, 7000}, {4000, 0, 1550}, player, vault)) return EXIT_FAILURE;

    constexpr auto hit = SpatialBox{{-800, 600, 400}, {800, 1400, 1900}};
    if (!cylinder_overlaps_box({0, 0, 1000}, player, hit)) return EXIT_FAILURE;
    if (cylinder_overlaps_box({0, 3500, 1000}, player, hit)) return EXIT_FAILURE;
    // The round corner stays outside this box, despite overlapping AABBs.
    if (cylinder_overlaps_box({1100, 0, 2200}, player, hit)) return EXIT_FAILURE;
    if (!cylinder_overlaps_box({1150, 0, 1500}, player, hit)) return EXIT_FAILURE;
    return EXIT_SUCCESS;
}
