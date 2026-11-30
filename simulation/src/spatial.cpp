#include "astra/sim/spatial.hpp"

#include <algorithm>
#include <cstdint>
#include <cstdlib>

namespace astra::sim {
namespace {

// Maps and the ABI are validated in this coordinate range. Products of
// distances and fractions fit int64 even after expanding a region.
constexpr std::int64_t max_coordinate = 4'000'000;
constexpr std::int64_t max_cylinder_size = 16'000;

bool valid(SpatialPoint point) noexcept {
    return std::abs(std::int64_t{point.x}) <= max_coordinate &&
           std::abs(std::int64_t{point.y}) <= max_coordinate &&
           std::abs(std::int64_t{point.z}) <= max_coordinate;
}

bool valid(SpatialBox box) noexcept {
    return valid(box.min) && valid(box.max) &&
           box.min.x < box.max.x && box.min.y < box.max.y && box.min.z < box.max.z;
}

bool valid(Cylinder cylinder) noexcept {
    return cylinder.radius > 0 && cylinder.radius <= max_cylinder_size &&
           cylinder.height > 0 && cylinder.height <= max_cylinder_size;
}

std::int64_t gap(std::int64_t start, std::int64_t end, std::int64_t low, std::int64_t high) noexcept {
    return std::max({low - end, start - high, std::int64_t{0}});
}

struct Fraction {
    std::int64_t numerator;
    std::int64_t denominator;
};

bool less(Fraction a, Fraction b) noexcept {
    return a.numerator * b.denominator < b.numerator * a.denominator;
}

bool intersect_axis(std::int64_t a, std::int64_t b, std::int64_t min, std::int64_t max,
                    Fraction& enter, Fraction& leave) noexcept {
    if (a == b) {
        return a > min && a < max;
    }
    const auto magnitude = std::abs(b - a);
    const auto near = Fraction{b > a ? min - a : a - max, magnitude};
    const auto far = Fraction{b > a ? max - a : a - min, magnitude};
    if (less(enter, near)) enter = near;
    if (less(far, leave)) leave = far;
    return less(enter, leave);
}

} // namespace

bool cylinder_overlaps_box(SpatialPoint feet, Cylinder cylinder, SpatialBox target) noexcept {
    if (!valid(feet) || !valid(cylinder) || !valid(target) ||
        feet.y > target.max.y || std::int64_t{feet.y} + cylinder.height < target.min.y) return false;
    const auto x = gap(feet.x, feet.x, target.min.x, target.max.x);
    const auto z = gap(feet.z, feet.z, target.min.z, target.max.z);
    return x * x + z * z <= std::int64_t{cylinder.radius} * cylinder.radius;
}

bool cylinder_crosses_region(SpatialPoint from, SpatialPoint to, Cylinder cylinder, SpatialBox region) noexcept {
    if (!valid(from) || !valid(to) || !valid(cylinder) || !valid(region)) return false;
    auto enter = Fraction{0, 1};
    auto leave = Fraction{1, 1};
    return intersect_axis(from.x, to.x, std::int64_t{region.min.x} - cylinder.radius,
                       std::int64_t{region.max.x} + cylinder.radius, enter, leave) &&
           intersect_axis(from.y, to.y, std::int64_t{region.min.y} - cylinder.height, region.max.y, enter, leave) &&
           intersect_axis(from.z, to.z, std::int64_t{region.min.z} - cylinder.radius,
                       std::int64_t{region.max.z} + cylinder.radius, enter, leave);
}

} // namespace astra::sim
