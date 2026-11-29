#pragma once

#include <astra/sim/behavior_tree_data.hpp>

#include <cstddef>
#include <cstdint>
#include <memory>
#include <optional>
#include <vector>

namespace astra::sim { class Arena; namespace checkpoint { class Writer; class Reader; } }

namespace astra::sim::bt {

enum class Status : std::uint8_t { success, failure, running };
enum class EndReason : std::uint8_t { success, failure, aborted };

struct TaskContext {
    Tick tick;
    NodeId node;
    TaskId task;
    std::span<const BoundArgument> arguments{};
    Blackboard* blackboard{};

    [[nodiscard]] const Value* argument(std::string_view name) const noexcept;
    bool write_argument(std::string_view name, Value value) const noexcept;
};

// Task implementations keep per-agent data and receive a stable node ID for per-action data.
class Tasks {
public:
    virtual ~Tasks() = default;
    [[nodiscard]] virtual bool test(TaskContext context) const noexcept = 0;
    [[nodiscard]] virtual Status update(TaskContext context) noexcept = 0;
    [[nodiscard]] virtual std::optional<std::int32_t> score(TaskContext) const noexcept {
        return std::nullopt;
    }
    virtual void start(TaskContext) noexcept {}
    virtual void end(TaskContext, EndReason) noexcept {}
};

class Node {
public:
    static Node action(TaskId task);
    static Node condition(TaskId task);
    static Node guard(TaskId condition, Node child, AbortMode abort_mode = AbortMode::self);
    static Node sequence(std::vector<Node> children);
    static Node selector(std::vector<Node> children);

    // Rechecks guards from first to last. The last branch may be an unconditional fallback.
    static Node priority_selector(std::vector<Node> children);
    static Node ranked_selector(std::vector<Node> children);
    static Node utility_selector(std::vector<Node> children);
    static Node scored(TaskId evaluator, Node child);
    static Node parallel(std::vector<Node> children, std::size_t successes_required);
    static Node parallel_complete(std::vector<Node> children);
    static Node invert(Node child);
    static Node wait(Tick duration);
    static Node repeat(Node child, std::uint32_t count);

private:
    Node(NodeKind kind, std::vector<Node> children = {}, TaskId task = {}, Tick parameter = {},
         AbortMode abort_mode = AbortMode::self);

    NodeKind kind_;
    std::vector<Node> children_;
    TaskId task_;
    Tick parameter_;
    AbortMode abort_mode_;
    std::string task_name_;
    std::vector<BoundArgument> arguments_;

    friend class Tree;
    friend class TreeCompiler;
};

class Tree {
public:
    explicit Tree(Node root);
    Tree(const TreeDescription& description, const TaskCatalog& tasks);
    Tree(const Tree&) = delete;
    Tree& operator=(const Tree&) = delete;

    [[nodiscard]] std::size_t node_count() const noexcept { return nodes_.size(); }
    [[nodiscard]] NodeKind node_kind(NodeId id) const;
    [[nodiscard]] std::string_view task_name(NodeId id) const;

private:
    struct Entry {
        NodeKind kind;
        TaskId task;
        Tick parameter;
        AbortMode abort_mode;
        std::vector<NodeId> children;
        std::string task_name;
        std::vector<BoundArgument> arguments;
    };

    NodeId append(Node node, std::optional<NodeKind> parent = std::nullopt);
    std::vector<VariableDescription> variables_;
    std::vector<Entry> nodes_;

    friend class Runner;
};

struct RunnerDescription {
    std::shared_ptr<const Tree> tree;
    std::vector<VariableValue> initial_variables{};
    std::size_t trace_capacity{};
};

enum class TraceKind : std::uint8_t { enter, condition, score, result, exit };

struct TraceEvent {
    Tick tick;
    NodeId node;
    TraceKind kind;
    std::optional<Status> status{};
    std::optional<EndReason> reason{};
    std::optional<std::int32_t> score{};

    bool operator==(const TraceEvent&) const = default;
};

class Runner {
public:
    explicit Runner(std::shared_ptr<const Tree> tree, std::size_t trace_capacity = 0);
    explicit Runner(RunnerDescription description);
    Runner(const Runner&) = delete;
    Runner& operator=(const Runner&) = delete;

    // Call once per simulation tick, with the tasks for this agent.
    [[nodiscard]] Status tick(Tick now, Tasks& tasks);
    void abort(Tick now, Tasks& tasks);

    [[nodiscard]] const Tree& tree() const noexcept { return *tree_; }
    [[nodiscard]] Blackboard& blackboard() noexcept { return blackboard_; }
    [[nodiscard]] const Blackboard& blackboard() const noexcept { return blackboard_; }
    [[nodiscard]] bool active(NodeId node) const noexcept;
    [[nodiscard]] std::span<const TraceEvent> trace() const noexcept { return trace_; }
    [[nodiscard]] bool trace_truncated() const noexcept { return trace_truncated_; }

private:
    struct Memory {
        bool active{};
        Tick started_at{};
        std::size_t cursor{};
        std::optional<NodeId> running_branch;
        std::optional<Status> completed;
    };

    struct RankedBranch {
        NodeId node;
        std::int32_t score;
    };

    TaskContext context(NodeId id, Tick now) noexcept;
    bool check_condition(NodeId id, Tick now, Tasks& tasks) noexcept;
    Status tick_node(NodeId id, Tick now, Tasks& tasks, bool guard_satisfied = false) noexcept;
    Status evaluate(NodeId id, Tick now, Tasks& tasks, bool guard_satisfied) noexcept;
    Status tick_selector(NodeId id, Tick now, Tasks& tasks) noexcept;
    Status tick_priority(NodeId id, Tick now, Tasks& tasks) noexcept;
    Status tick_reactive_child(
        Memory& parent, NodeId child, Tick now, Tasks& tasks, bool guard_satisfied = false) noexcept;
    Status tick_scored(NodeId id, Tick now, Tasks& tasks, bool refresh_scores) noexcept;
    Status tick_parallel(NodeId id, Tick now, Tasks& tasks) noexcept;
    void end_node(NodeId id, Tick now, Tasks& tasks, EndReason reason) noexcept;
    void record(TraceEvent event) noexcept;
    void clear_trace() noexcept;
    void write_checkpoint(checkpoint::Writer& writer) const;
    void read_checkpoint(checkpoint::Reader& reader, Tick now, bool may_be_idle);

    std::shared_ptr<const Tree> tree_;
    Blackboard blackboard_;
    std::vector<Memory> memory_;
    std::vector<bool> condition_values_;
    std::vector<std::vector<RankedBranch>> rankings_;
    std::optional<Tick> last_tick_;
    std::size_t trace_capacity_;
    std::vector<TraceEvent> trace_;
    bool trace_truncated_{};

    friend class astra::sim::Arena;
};

} // namespace astra::sim::bt
