#pragma once

#include <astra/sim/behavior_tree_data.hpp>

#include <bit>
#include <concepts>
#include <limits>
#include <stdexcept>
#include <type_traits>

namespace astra::sim::checkpoint {

inline constexpr std::size_t max_bytes = 256 * 1024;

inline void require(bool valid) {
    if (!valid) throw std::invalid_argument("Invalid simulation checkpoint.");
}

class Writer {
public:
    explicit Writer(std::size_t limit = max_bytes) : limit_(limit) {}

    template<std::unsigned_integral T>
    void number(T value) {
        reserve(sizeof(T));
        for (std::size_t i = 0; i < sizeof(T); ++i) {
            bytes_.push_back(static_cast<std::uint8_t>(value >> (8 * i)));
        }
    }

    void flag(bool value) { number<std::uint8_t>(value ? 1 : 0); }
    void integer(std::int32_t value) { number(std::bit_cast<std::uint32_t>(value)); }
    void position(Position value) { integer(value.x); integer(value.z); }
    void count(std::size_t size) {
        require(size <= std::numeric_limits<std::uint32_t>::max());
        number(static_cast<std::uint32_t>(size));
    }

    void string(std::string_view value) {
        count(value.size());
        reserve(value.size());
        bytes_.insert(bytes_.end(), value.begin(), value.end());
    }

    template<class Variant>
    void value(const Variant& input) {
        number(static_cast<std::uint8_t>(input.index()));
        std::visit([this](const auto& item) {
            using T = std::decay_t<decltype(item)>;
            if constexpr (std::is_same_v<T, std::int32_t>) integer(item);
            else if constexpr (std::is_same_v<T, FixedPoint>) integer(item.raw);
            else if constexpr (std::is_same_v<T, bool>) flag(item);
            else if constexpr (std::is_same_v<T, std::string>) string(item);
            else if constexpr (std::is_same_v<T, ActorId>) number(static_cast<std::uint32_t>(item));
            else if constexpr (std::is_same_v<T, Position>) position(item);
        }, input);
    }

    [[nodiscard]] std::vector<std::uint8_t> finish() && { return std::move(bytes_); }

private:
    void reserve(std::size_t extra) const {
        if (extra > limit_ - bytes_.size()) throw std::length_error("Simulation checkpoint exceeds its byte budget.");
    }
    std::size_t limit_;
    std::vector<std::uint8_t> bytes_;
};

class Reader {
public:
    explicit Reader(std::span<const std::uint8_t> bytes, std::size_t limit = max_bytes) : bytes_(bytes) {
        require(bytes.size() <= limit);
    }

    template<std::unsigned_integral T>
    [[nodiscard]] T number() {
        const auto raw = take(sizeof(T));
        std::uint64_t result = 0;
        for (std::size_t i = 0; i < sizeof(T); ++i) {
            result |= std::uint64_t{raw[i]} << (8 * i);
        }
        return static_cast<T>(result);
    }

    [[nodiscard]] bool flag() {
        const auto value = number<std::uint8_t>();
        require(value <= 1);
        return value != 0;
    }

    [[nodiscard]] std::int32_t integer() { return std::bit_cast<std::int32_t>(number<std::uint32_t>()); }
    [[nodiscard]] Position position() { return {integer(), integer()}; }
    [[nodiscard]] std::uint32_t count(std::size_t limit) {
        const auto value = number<std::uint32_t>();
        require(value <= limit);
        return value;
    }

    [[nodiscard]] std::string string() {
        const auto value = take(count(bytes_.size()));
        return {value.begin(), value.end()};
    }

    template<class Variant>
    [[nodiscard]] Variant value() {
        switch (number<std::uint8_t>()) {
        case 0: return integer();
        case 1: return FixedPoint{integer()};
        case 2: return flag();
        case 3: return string();
        case 4: if constexpr (std::is_same_v<Variant, bt::Value>) return static_cast<ActorId>(number<std::uint32_t>()); break;
        case 5: if constexpr (std::is_same_v<Variant, bt::Value>) return position(); break;
        }
        throw std::invalid_argument("Invalid checkpoint value type.");
    }

    [[nodiscard]] std::size_t remaining() const noexcept { return bytes_.size(); }

private:
    [[nodiscard]] std::span<const std::uint8_t> take(std::size_t size) {
        require(size <= bytes_.size());
        const auto result = bytes_.first(size);
        bytes_ = bytes_.subspan(size);
        return result;
    }

    std::span<const std::uint8_t> bytes_;
};

} // namespace astra::sim::checkpoint
