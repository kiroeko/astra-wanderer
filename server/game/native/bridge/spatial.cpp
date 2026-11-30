#include "astra_sim_bridge.h"

#include <astra/sim/spatial.hpp>
#include <astra/sim/octree.hpp>

using namespace astra::sim;

namespace {
SpatialPoint point(AstraSpatialPoint value) { return {value.x, value.y, value.z}; }
SpatialBox box(AstraSpatialBox value) { return {point(value.min), point(value.max)}; }
} // namespace

void* astra_octree_create(const AstraSpatialBox* bounds, const AstraOctreeEntry* entries, uint32_t count) {
    if (!bounds || (count && !entries) || count > 1'000'000) return nullptr;
    try {
        std::vector<OctreeEntry> items;
        items.reserve(count);
        for (uint32_t i = 0; i < count; ++i) items.push_back({box(entries[i].bounds), entries[i].id});
        return new Octree(box(*bounds), items);
    } catch (...) {
        return nullptr;
    }
}

void astra_octree_destroy(void* tree) {
    delete static_cast<Octree*>(tree);
}

uint32_t astra_octree_query(const void* tree, const AstraSpatialBox* bounds, uint32_t* ids, uint32_t capacity) {
    if (!tree || !bounds || (capacity && !ids)) return 0;
    return static_cast<const Octree*>(tree)->query(box(*bounds), {ids, capacity});
}

uint32_t astra_cylinder_overlaps_box(const AstraSpatialPoint* feet,
    int32_t radius, int32_t height, const AstraSpatialBox* bounds) {
    return feet && bounds && cylinder_overlaps_box(point(*feet), {radius, height}, box(*bounds));
}

uint32_t astra_cylinder_crosses_region(const AstraSpatialPoint* from, const AstraSpatialPoint* to,
    int32_t radius, int32_t height, const AstraSpatialBox* bounds) {
    return from && to && bounds && cylinder_crosses_region(point(*from), point(*to), {radius, height}, box(*bounds));
}
