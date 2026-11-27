#include <astra/sim/behavior_tree.hpp>

#include <algorithm>
#include <limits>
#include <stdexcept>
#include <utility>

namespace astra::sim::bt {
namespace {

bool has_type(const Value& value, ValueType type) noexcept {
    switch (type) {
    case ValueType::integer: return std::holds_alternative<std::int32_t>(value);
    case ValueType::decimal: return std::holds_alternative<FixedPoint>(value);
    case ValueType::boolean: return std::holds_alternative<bool>(value);
    case ValueType::string: return std::holds_alternative<std::string>(value);
    case ValueType::actor: return std::holds_alternative<ActorId>(value);
    case ValueType::position: return std::holds_alternative<Position>(value);
    case ValueType::unspecified: return false;
    }
    return false;
}

bool valid_type(ValueType type) noexcept {
    return type >= ValueType::integer && type <= ValueType::position;
}

void validate_names(const auto& entries, std::string_view collection) {
    for (std::size_t i = 0; i < entries.size(); ++i) {
        const auto& name = entries[i].name;
        const auto previous = std::span(entries).first(i);
        const auto duplicate = std::ranges::any_of(previous, [&](const auto& entry) { return entry.name == name; });
        if (name.empty() || duplicate) {
            throw std::invalid_argument(std::string(collection) + " contains an empty or repeated name: " + name);
        }
    }
}

std::optional<TaskKind> task_kind(NodeKind kind) noexcept {
    switch (kind) {
    case NodeKind::action: return TaskKind::action;
    case NodeKind::condition:
    case NodeKind::guard: return TaskKind::condition;
    case NodeKind::scored: return TaskKind::score;
    default: return std::nullopt;
    }
}

} // namespace

TaskCatalog::TaskCatalog(std::vector<TaskDescription> tasks) : tasks_(std::move(tasks)) {
    validate_names(tasks_, "Behavior task catalog");
    for (std::size_t i = 0; i < tasks_.size(); ++i) {
        const auto& task = tasks_[i];
        if (task.kind < TaskKind::action || task.kind > TaskKind::score) {
            throw std::invalid_argument("Invalid behavior task kind: " + task.name);
        }
        const auto previous = std::span(tasks_).first(i);
        if (std::ranges::any_of(previous, [&](const auto& other) { return other.kind == task.kind && other.id == task.id; })) {
            throw std::invalid_argument("Repeated behavior task ID: " + task.name);
        }
        validate_names(task.parameters, "Behavior task parameters");
        for (const auto& parameter : task.parameters) {
            if (!valid_type(parameter.type) ||
                (parameter.default_value &&
                 (parameter.requires_variable || !has_type(*parameter.default_value, parameter.type)))) {
                throw std::invalid_argument("Invalid behavior parameter: " + task.name + "." + parameter.name);
            }
        }
    }
}

const TaskDescription& TaskCatalog::require(std::string_view name) const {
    const auto found = std::ranges::find(tasks_, name, &TaskDescription::name);
    if (found == tasks_.end()) {
        throw std::invalid_argument("Unknown behavior task: " + std::string(name));
    }
    return *found;
}

Blackboard::Blackboard(
    std::span<const VariableDescription> variables, std::span<const VariableValue> initial_variables)
    : variables_(variables) {
    validate_names(initial_variables, "Behavior initial variables");
    values_.reserve(variables.size());
    for (const auto& variable : variables) {
        values_.push_back(variable.initial);
    }
    for (const auto& initial : initial_variables) {
        const auto index = find(initial.name);
        if (!index) {
            throw std::invalid_argument("Unknown behavior initial variable: " + initial.name);
        }
        if (!initial.value) {
            values_[*index].reset();
        } else if (!set_at(*index, *initial.value)) {
            throw std::invalid_argument("Behavior initial variable type mismatch: " + initial.name);
        }
    }
}

std::optional<std::size_t> Blackboard::find(std::string_view name) const noexcept {
    const auto found = std::ranges::find(variables_, name, &VariableDescription::name);
    if (found == variables_.end()) {
        return std::nullopt;
    }
    return static_cast<std::size_t>(found - variables_.begin());
}

const Value* Blackboard::get_at(std::size_t index) const noexcept {
    return index < values_.size() && values_[index] ? &*values_[index] : nullptr;
}

bool Blackboard::set_at(std::size_t index, Value value) noexcept {
    if (index >= variables_.size() || !has_type(value, variables_[index].type)) {
        return false;
    }
    values_[index] = std::move(value);
    return true;
}

const Value* Blackboard::get(std::string_view name) const noexcept {
    const auto index = find(name);
    return index ? get_at(*index) : nullptr;
}

bool Blackboard::set(std::string_view name, Value value) noexcept {
    const auto index = find(name);
    return index && set_at(*index, std::move(value));
}

bool Blackboard::clear(std::string_view name) noexcept {
    if (const auto index = find(name)) {
        values_[*index].reset();
        return true;
    }
    return false;
}

const Value* TaskContext::argument(std::string_view name) const noexcept {
    const auto found = std::ranges::find(arguments, name, &BoundArgument::name);
    if (found == arguments.end()) {
        return nullptr;
    }
    if (const auto* literal = std::get_if<Value>(&found->binding)) {
        return literal;
    }
    const auto* index = std::get_if<std::size_t>(&found->binding);
    return index && blackboard ? blackboard->get_at(*index) : nullptr;
}

bool TaskContext::write_argument(std::string_view name, Value value) const noexcept {
    const auto found = std::ranges::find(arguments, name, &BoundArgument::name);
    if (found == arguments.end() || !blackboard) {
        return false;
    }
    const auto* index = std::get_if<std::size_t>(&found->binding);
    return index && blackboard->set_at(*index, std::move(value));
}

class TreeCompiler {
public:
    TreeCompiler(const TreeDescription& description, const TaskCatalog& tasks)
        : description_(description), tasks_(tasks) {
        validate_names(description_.variables, "Behavior variables");
        validate_names(description_.subtrees, "Behavior subtrees");
        for (const auto& variable : description_.variables) {
            if (!valid_type(variable.type) || (variable.initial && !has_type(*variable.initial, variable.type))) {
                throw std::invalid_argument("Invalid initial value or type for behavior variable: " + variable.name);
            }
        }
    }

    Node compile() {
        return compile_node(description_.root, {});
    }

private:
    struct Alias {
        std::string_view name;
        std::size_t index;
    };

    std::size_t resolve_variable(std::string_view name, std::span<const Alias> aliases) const {
        const auto alias = std::ranges::find(aliases, name, &Alias::name);
        if (alias != aliases.end()) {
            return alias->index;
        }
        const auto found = std::ranges::find(description_.variables, name, &VariableDescription::name);
        if (found == description_.variables.end()) {
            throw std::invalid_argument("Unknown behavior variable: " + std::string(name));
        }
        return static_cast<std::size_t>(found - description_.variables.begin());
    }

    std::vector<BoundArgument> bind_arguments(
        const NodeDescription& node, const TaskDescription& task, std::span<const Alias> aliases) const {
        validate_names(node.arguments, "Behavior arguments");
        for (const auto& argument : node.arguments) {
            if (std::ranges::find(task.parameters, argument.name, &ParameterDescription::name) == task.parameters.end()) {
                throw std::invalid_argument("Unknown behavior parameter: " + task.name + "." + argument.name);
            }
        }

        std::vector<BoundArgument> bindings;
        bindings.reserve(task.parameters.size());
        for (const auto& parameter : task.parameters) {
            const auto argument = std::ranges::find(node.arguments, parameter.name, &Argument::name);
            if (argument == node.arguments.end()) {
                if (!parameter.default_value) {
                    throw std::invalid_argument("Missing behavior argument: " + task.name + "." + parameter.name);
                }
                bindings.push_back({parameter.name, *parameter.default_value});
            } else if (const auto* reference = std::get_if<VariableReference>(&argument->value)) {
                const auto index = resolve_variable(reference->name, aliases);
                if (description_.variables[index].type != parameter.type) {
                    throw std::invalid_argument("Behavior variable type mismatch: " + task.name + "." + parameter.name);
                }
                bindings.push_back({parameter.name, index});
            } else if (const auto* literal = std::get_if<Value>(&argument->value);
                       literal && !parameter.requires_variable && has_type(*literal, parameter.type)) {
                bindings.push_back({parameter.name, *literal});
            } else {
                throw std::invalid_argument("Invalid behavior argument: " + task.name + "." + parameter.name);
            }
        }
        return bindings;
    }

    Node expand_subtree(const NodeDescription& node, std::span<const Alias> aliases) {
        if (!node.task.empty() || !node.arguments.empty() || !node.children.empty() || node.parameter != 0 ||
            node.abort_mode != AbortMode::self) {
            throw std::invalid_argument("Subtree references only accept a name and variable mappings.");
        }
        const auto found = std::ranges::find(description_.subtrees, node.subtree, &SubtreeDescription::name);
        if (found == description_.subtrees.end()) {
            throw std::invalid_argument("Unknown behavior subtree: " + node.subtree);
        }
        if (std::ranges::find(expanding_, found->name) != expanding_.end()) {
            throw std::invalid_argument("Cyclic behavior subtree reference: " + node.subtree);
        }

        std::vector<Alias> mapped(aliases.begin(), aliases.end());
        for (std::size_t i = 0; i < node.variables.size(); ++i) {
            const auto& mapping = node.variables[i];
            const auto previous = std::span(node.variables).first(i);
            if (mapping.local.empty() || std::ranges::find(previous, mapping.local, &VariableMapping::local) != previous.end()) {
                throw std::invalid_argument("Invalid or repeated subtree variable: " + mapping.local);
            }
            const auto index = resolve_variable(mapping.parent, aliases);
            const auto existing = std::ranges::find(mapped, mapping.local, &Alias::name);
            if (existing == mapped.end()) {
                mapped.push_back({mapping.local, index});
            } else {
                existing->index = index;
            }
        }

        expanding_.push_back(found->name);
        auto result = compile_node(found->root, mapped);
        expanding_.pop_back();
        return result;
    }

    static Node make_node(const NodeDescription& node, TaskId task, std::vector<Node> children) {
        const auto take_child = [&]() -> Node {
            if (children.size() != 1) {
                throw std::invalid_argument("This behavior node requires exactly one child.");
            }
            return std::move(children.front());
        };
        if (!children.empty() &&
            (node.kind == NodeKind::action || node.kind == NodeKind::condition || node.kind == NodeKind::wait)) {
            throw std::invalid_argument("A behavior leaf cannot have children.");
        }
        switch (node.kind) {
        case NodeKind::action: return Node::action(task);
        case NodeKind::condition: return Node::condition(task);
        case NodeKind::guard: return Node::guard(task, take_child(), node.abort_mode);
        case NodeKind::sequence: return Node::sequence(std::move(children));
        case NodeKind::selector: return Node::selector(std::move(children));
        case NodeKind::priority_selector: return Node::priority_selector(std::move(children));
        case NodeKind::ranked_selector: return Node::ranked_selector(std::move(children));
        case NodeKind::utility_selector: return Node::utility_selector(std::move(children));
        case NodeKind::scored: return Node::scored(task, take_child());
        case NodeKind::parallel:
            if (node.parameter > children.size()) {
                throw std::invalid_argument("Behavior parallel threshold exceeds its child count.");
            }
            return Node::parallel(std::move(children), static_cast<std::size_t>(node.parameter));
        case NodeKind::parallel_complete: return Node::parallel_complete(std::move(children));
        case NodeKind::invert: return Node::invert(take_child());
        case NodeKind::wait: return Node::wait(node.parameter);
        case NodeKind::repeat:
            if (node.parameter > std::numeric_limits<std::uint32_t>::max()) {
                throw std::invalid_argument("Behavior repeat count exceeds uint32.");
            }
            return Node::repeat(take_child(), static_cast<std::uint32_t>(node.parameter));
        case NodeKind::subtree:
        case NodeKind::unspecified:
            break;
        }
        throw std::invalid_argument("Invalid behavior node kind.");
    }

    Node compile_node(const NodeDescription& node, std::span<const Alias> aliases) {
        if (node.kind == NodeKind::subtree) {
            return expand_subtree(node, aliases);
        }
        if (!node.subtree.empty() || !node.variables.empty() ||
            (node.kind != NodeKind::guard && node.abort_mode != AbortMode::self) ||
            (node.parameter != 0 && node.kind != NodeKind::wait && node.kind != NodeKind::repeat &&
             node.kind != NodeKind::parallel)) {
            throw std::invalid_argument("Behavior node has fields that are invalid for its kind.");
        }

        const TaskDescription* task = nullptr;
        if (const auto kind = task_kind(node.kind)) {
            task = &tasks_.require(node.task);
            if (task->kind != *kind) {
                throw std::invalid_argument("Behavior task kind mismatch: " + node.task);
            }
        } else if (!node.task.empty() || !node.arguments.empty()) {
            throw std::invalid_argument("This behavior node does not accept a task.");
        }

        std::vector<Node> children;
        children.reserve(node.children.size());
        for (const auto& child : node.children) {
            children.push_back(compile_node(child, aliases));
        }
        auto result = make_node(node, task ? task->id : TaskId{}, std::move(children));
        if (task) {
            result.task_name_ = task->name;
            result.arguments_ = bind_arguments(node, *task, aliases);
        }
        return result;
    }

    const TreeDescription& description_;
    const TaskCatalog& tasks_;
    std::vector<std::string_view> expanding_;
};

Tree::Tree(const TreeDescription& description, const TaskCatalog& tasks) : variables_(description.variables) {
    append(TreeCompiler(description, tasks).compile());
}

} // namespace astra::sim::bt
