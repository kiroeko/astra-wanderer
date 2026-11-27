#pragma once

#include <astra/sim/attributes.hpp>
#include <astra/sim/tick.hpp>
#include <astra/sim/world_types.hpp>

#include <cstddef>
#include <cstdint>
#include <optional>
#include <span>
#include <string>
#include <string_view>
#include <variant>
#include <vector>

namespace astra::sim::bt {

using TaskId = std::uint32_t;
using NodeId = std::size_t;

enum class ValueType : std::uint8_t { unspecified, integer, decimal, boolean, string, actor, position };
using Value = std::variant<std::int32_t, FixedPoint, bool, std::string, ActorId, Position>;

struct VariableDescription {
    std::string name;
    ValueType type{ValueType::unspecified};
    std::optional<Value> initial{};
};

struct VariableValue {
    std::string name;
    // An empty value clears this instance's default.
    std::optional<Value> value{};
};

struct VariableReference {
    std::string name;
};

struct Argument {
    std::string name;
    std::variant<Value, VariableReference> value;
};

struct ParameterDescription {
    std::string name;
    ValueType type{ValueType::unspecified};
    std::optional<Value> default_value{};
    bool requires_variable{};
};

enum class TaskKind : std::uint8_t { unspecified, action, condition, score };

struct TaskDescription {
    std::string name;
    TaskId id{};
    TaskKind kind{TaskKind::unspecified};
    std::vector<ParameterDescription> parameters{};
};

class TaskCatalog {
public:
    explicit TaskCatalog(std::vector<TaskDescription> tasks);

    [[nodiscard]] const TaskDescription& require(std::string_view name) const;

private:
    std::vector<TaskDescription> tasks_;
};

enum class NodeKind : std::uint8_t {
    unspecified, action, condition, guard, sequence, selector, priority_selector, ranked_selector, utility_selector,
    scored, parallel, parallel_complete, invert, wait, repeat, subtree,
};

enum class AbortMode : std::uint8_t { none, self, lower_priority, both };

struct VariableMapping {
    std::string local;
    std::string parent;
};

struct NodeDescription {
    NodeKind kind{NodeKind::unspecified};
    std::string task{};
    std::vector<Argument> arguments{};
    std::vector<NodeDescription> children{};
    // Wait duration, repeat count or parallel success threshold, depending on kind.
    Tick parameter{};
    AbortMode abort_mode{AbortMode::self};
    std::string subtree{};
    std::vector<VariableMapping> variables{};
};

struct SubtreeDescription {
    std::string name;
    NodeDescription root;
};

struct TreeDescription {
    NodeDescription root;
    std::vector<VariableDescription> variables{};
    std::vector<SubtreeDescription> subtrees{};
};

class Blackboard {
public:
    Blackboard(const Blackboard&) = delete;
    Blackboard& operator=(const Blackboard&) = delete;

    [[nodiscard]] const Value* get(std::string_view name) const noexcept;
    bool set(std::string_view name, Value value) noexcept;
    bool clear(std::string_view name) noexcept;

private:
    Blackboard(std::span<const VariableDescription> variables, std::span<const VariableValue> initial_variables);

    [[nodiscard]] std::optional<std::size_t> find(std::string_view name) const noexcept;
    [[nodiscard]] const Value* get_at(std::size_t index) const noexcept;
    bool set_at(std::size_t index, Value value) noexcept;

    std::span<const VariableDescription> variables_;
    std::vector<std::optional<Value>> values_;

    friend class Runner;
    friend struct TaskContext;
};

struct BoundArgument {
    std::string name;
    // A size_t is an index into this instance's blackboard.
    std::variant<Value, std::size_t> binding;
};

} // namespace astra::sim::bt
