#pragma once

#include <cstdint>

namespace astra::sim {

struct SpatialPoint {
    std::int32_t x, y, z;
};

struct SpatialBox {
    SpatialPoint min, max;
};

struct Cylinder {
    std::int32_t radius, height;
};

// feet is the center of the bottom of the vertical cylinder.
[[nodiscard]] bool cylinder_overlaps_box(SpatialPoint feet, Cylinder cylinder, SpatialBox target) noexcept;

// Reserved gameplay regions use the conservative swept bounds of the cylinder.
// A path tangent to an exterior face can move parallel to that face.
[[nodiscard]] bool cylinder_crosses_region(
    SpatialPoint from, SpatialPoint to, Cylinder cylinder, SpatialBox region) noexcept;

} // namespace astra::sim
