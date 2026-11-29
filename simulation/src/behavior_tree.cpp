#include <astra/sim/behavior_tree.hpp>

#include "checkpoint.hpp"

#include <algorithm>
#include <stdexcept>
#include <utility>

namespace astra::sim::bt {
namespace {

std::shared_ptr<const Tree> require_tree(std::shared_ptr<const Tree> tree) {
    if (!tree) {
        throw std::invalid_argument("A behavior runner requires a tree.");
    }
    return tree;
}

bool checks_self(AbortMode mode) noexcept {
    return mode == AbortMode::self || mode == AbortMode::both;
}

bool checks_lower_priority(AbortMode mode) noexcept {
    return mode == AbortMode::lower_priority || mode == AbortMode::both;
}

std::vector<Node> single_child(Node child) {
    std::vector<Node> children;
    children.push_back(std::move(child));
    return children;
}

} // namespace

Node::Node(NodeKind kind, std::vector<Node> children, TaskId task, Tick parameter, AbortMode abort_mode)
    : kind_(kind), children_(std::move(children)), task_(task), parameter_(parameter), abort_mode_(abort_mode) {}

Node Node::action(TaskId task) {
    return {NodeKind::action, {}, task};
}

Node Node::condition(TaskId task) {
    return {NodeKind::condition, {}, task};
}

Node Node::guard(TaskId condition, Node child, AbortMode abort_mode) {
    if (abort_mode < AbortMode::none || abort_mode > AbortMode::both) {
        throw std::invalid_argument("Invalid behavior guard abort mode.");
    }
    return {NodeKind::guard, single_child(std::move(child)), condition, {}, abort_mode};
}

Node Node::sequence(std::vector<Node> children) {
    if (children.empty()) {
        throw std::invalid_argument("A behavior sequence requires children.");
    }
    return {NodeKind::sequence, std::move(children)};
}

Node Node::selector(std::vector<Node> children) {
    if (children.empty()) {
        throw std::invalid_argument("A behavior selector requires children.");
    }
    return {NodeKind::selector, std::move(children)};
}

Node Node::priority_selector(std::vector<Node> children) {
    if (children.empty()) {
        throw std::invalid_argument("A priority selector requires children.");
    }
    for (std::size_t i = 0; i + 1 < children.size(); ++i) {
        if (children[i].kind_ != NodeKind::guard) {
            throw std::invalid_argument("Each priority branch before the fallback requires a guard.");
        }
    }
    return {NodeKind::priority_selector, std::move(children)};
}

Node Node::ranked_selector(std::vector<Node> children) {
    if (children.empty()) {
        throw std::invalid_argument("A ranked selector requires scored children.");
    }
    return {NodeKind::ranked_selector, std::move(children)};
}

Node Node::utility_selector(std::vector<Node> children) {
    if (children.empty()) {
        throw std::invalid_argument("A utility selector requires scored children.");
    }
    return {NodeKind::utility_selector, std::move(children)};
}

Node Node::scored(TaskId evaluator, Node child) {
    return {NodeKind::scored, single_child(std::move(child)), evaluator};
}

Node Node::parallel(std::vector<Node> children, std::size_t successes_required) {
    if (successes_required == 0 || successes_required > children.size()) {
        throw std::invalid_argument("A parallel node requires a success threshold within its child count.");
    }
    return {NodeKind::parallel, std::move(children), {}, successes_required};
}

Node Node::parallel_complete(std::vector<Node> children) {
    if (children.empty()) {
        throw std::invalid_argument("Parallel Complete requires children.");
    }
    return {NodeKind::parallel_complete, std::move(children)};
}

Node Node::invert(Node child) {
    return {NodeKind::invert, single_child(std::move(child))};
}

Node Node::wait(Tick duration) {
    return {NodeKind::wait, {}, {}, duration};
}

Node Node::repeat(Node child, std::uint32_t count) {
    if (count == 0) {
        throw std::invalid_argument("A repeat node requires a positive count.");
    }
    return {NodeKind::repeat, single_child(std::move(child)), {}, count};
}

Tree::Tree(Node root) {
    append(std::move(root));
}

NodeKind Tree::node_kind(NodeId id) const {
    return nodes_.at(id).kind;
}

std::string_view Tree::task_name(NodeId id) const {
    return nodes_.at(id).task_name;
}

NodeId Tree::append(Node node, std::optional<NodeKind> parent) {
    const bool scored_parent = parent == NodeKind::ranked_selector || parent == NodeKind::utility_selector;
    if ((node.kind_ == NodeKind::scored) != scored_parent) {
        throw std::invalid_argument("Scored nodes are required as direct children of ranked and utility selectors.");
    }
    if (node.kind_ == NodeKind::guard) {
        if (checks_lower_priority(node.abort_mode_) && parent != NodeKind::selector) {
            throw std::invalid_argument("A lower-priority guard must be a direct child of a selector.");
        }
        if (parent == NodeKind::priority_selector && node.abort_mode_ != AbortMode::self) {
            throw std::invalid_argument("Use a selector to configure guard abort modes.");
        }
    }
    const NodeId id = nodes_.size();
    nodes_.push_back({node.kind_, node.task_, node.parameter_, node.abort_mode_, {},
                      std::move(node.task_name_), std::move(node.arguments_)});
    for (auto& child : node.children_) {
        const NodeId child_id = append(std::move(child), node.kind_);
        nodes_[id].children.push_back(child_id);
    }
    return id;
}

Runner::Runner(std::shared_ptr<const Tree> tree, std::size_t trace_capacity)
    : Runner(RunnerDescription{.tree = std::move(tree), .trace_capacity = trace_capacity}) {}

Runner::Runner(RunnerDescription description)
    : tree_(require_tree(std::move(description.tree))),
      blackboard_(tree_->variables_, description.initial_variables),
      trace_capacity_(description.trace_capacity) {
    memory_.resize(tree_->nodes_.size());
    condition_values_.resize(tree_->nodes_.size());
    rankings_.resize(tree_->nodes_.size());
    for (NodeId id = 0; id < tree_->nodes_.size(); ++id) {
        const auto& node = tree_->nodes_[id];
        if (node.kind == NodeKind::ranked_selector || node.kind == NodeKind::utility_selector) {
            rankings_[id].reserve(node.children.size());
        }
    }
    trace_.reserve(trace_capacity_);
}

bool Runner::active(NodeId node) const noexcept {
    return node < memory_.size() && memory_[node].active;
}

void Runner::write_checkpoint(checkpoint::Writer& writer) const {
    writer.flag(last_tick_.has_value());
    if (last_tick_) writer.number(*last_tick_);
    writer.count(memory_.size());
    for (NodeId id = 0; id < memory_.size(); ++id) {
        const auto& memory = memory_[id];
        writer.flag(memory.active);
        writer.number(memory.started_at);
        writer.count(memory.cursor);
        writer.flag(memory.running_branch.has_value());
        if (memory.running_branch) writer.count(*memory.running_branch);
        writer.flag(memory.completed.has_value());
        if (memory.completed) writer.number(static_cast<std::uint8_t>(*memory.completed));
        writer.flag(condition_values_[id]);
        const auto& branches = rankings_[id];
        writer.count(branches.size());
        for (const auto& branch : branches) {
            writer.count(branch.node);
            writer.integer(branch.score);
        }
    }
    writer.count(blackboard_.values_.size());
    for (const auto& value : blackboard_.values_) {
        writer.flag(value.has_value());
        if (value) writer.value(*value);
    }
}

void Runner::read_checkpoint(checkpoint::Reader& reader, Tick now, bool may_be_idle) {
    using checkpoint::require;
    last_tick_ = reader.flag() ? std::optional{reader.number<Tick>()} : std::nullopt;
    const auto last_step = last_tick_.value_or(0);
    require((may_be_idle ? last_step <= now : last_step == now) && reader.count(memory_.size()) == memory_.size());
    for (NodeId id = 0; id < memory_.size(); ++id) {
        auto& memory = memory_[id];
        const auto& node = tree_->nodes_[id];
        memory.active = reader.flag();
        memory.started_at = reader.number<Tick>();
        require(memory.started_at <= last_step && (!memory.active || last_tick_.has_value()));
        const auto cursor_limit = node.kind == NodeKind::repeat ? node.parameter : node.children.size();
        memory.cursor = reader.count(cursor_limit);
        const auto is_child = [&](NodeId candidate) { return std::ranges::find(node.children, candidate) != node.children.end(); };
        if (reader.flag()) {
            memory.running_branch = reader.count(memory_.size() - 1);
            require(is_child(*memory.running_branch));
        }
        if (reader.flag()) {
            const auto completed = reader.number<std::uint8_t>();
            require(completed <= static_cast<std::uint8_t>(Status::failure));
            memory.completed = static_cast<Status>(completed);
        }
        condition_values_[id] = reader.flag();
        const bool ranked = node.kind == NodeKind::ranked_selector || node.kind == NodeKind::utility_selector;
        const auto count = reader.count(ranked ? node.children.size() : 0);
        auto& branches = rankings_[id];
        for (std::uint32_t i = 0; i < count; ++i) {
            const auto child = reader.count(memory_.size() - 1);
            require(is_child(child) && std::ranges::find(branches, child, &RankedBranch::node) == branches.end());
            branches.push_back({child, reader.integer()});
        }
        require(!ranked || memory.cursor <= branches.size());
    }
    require(reader.count(blackboard_.values_.size()) == blackboard_.values_.size());
    for (std::size_t index = 0; index < blackboard_.values_.size(); ++index) {
        if (reader.flag()) {
            require(blackboard_.set_at(index, reader.value<Value>()));
        } else {
            blackboard_.values_[index].reset();
        }
    }
}

Status Runner::tick(Tick now, Tasks& tasks) {
    if (last_tick_ && now <= *last_tick_) {
        throw std::invalid_argument("Behavior ticks must advance.");
    }
    clear_trace();
    last_tick_ = now;
    return tick_node(0, now, tasks);
}

void Runner::abort(Tick now, Tasks& tasks) {
    if (last_tick_ && now < *last_tick_) {
        throw std::invalid_argument("A behavior cannot be aborted in the past.");
    }
    if (last_tick_ != now) {
        clear_trace();
    }
    last_tick_ = now;
    end_node(0, now, tasks, EndReason::aborted);
}

TaskContext Runner::context(NodeId id, Tick now) noexcept {
    const auto& node = tree_->nodes_[id];
    return {now, id, node.task, node.arguments, &blackboard_};
}

bool Runner::check_condition(NodeId id, Tick now, Tasks& tasks) noexcept {
    const auto passed = tasks.test(context(id, now));
    condition_values_[id] = passed;
    record({now, id, TraceKind::condition, passed ? Status::success : Status::failure});
    return passed;
}

Status Runner::tick_node(NodeId id, Tick now, Tasks& tasks, bool guard_satisfied) noexcept {
    auto& memory = memory_[id];
    const auto& node = tree_->nodes_[id];
    if (!memory.active) {
        memory.active = true;
        memory.started_at = now;
        record({now, id, TraceKind::enter});
        if (node.kind == NodeKind::action) {
            tasks.start(context(id, now));
        }
    }

    const Status result = evaluate(id, now, tasks, guard_satisfied);
    record({now, id, TraceKind::result, result});
    if (result != Status::running) {
        end_node(id, now, tasks, result == Status::success ? EndReason::success : EndReason::failure);
    }
    return result;
}

Status Runner::evaluate(NodeId id, Tick now, Tasks& tasks, bool guard_satisfied) noexcept {
    const auto& node = tree_->nodes_[id];
    auto& memory = memory_[id];
    switch (node.kind) {
    case NodeKind::action:
        return tasks.update(context(id, now));
    case NodeKind::condition:
        return check_condition(id, now, tasks) ? Status::success : Status::failure;
    case NodeKind::guard: {
        const auto child = node.children.front();
        if (guard_satisfied || (memory_[child].active && !checks_self(node.abort_mode)) ||
            check_condition(id, now, tasks)) {
            return tick_node(child, now, tasks);
        }
        return Status::failure;
    }
    case NodeKind::sequence:
        while (memory.cursor < node.children.size()) {
            const Status result = tick_node(node.children[memory.cursor], now, tasks);
            if (result != Status::success) {
                return result;
            }
            ++memory.cursor;
        }
        return Status::success;
    case NodeKind::selector:
        return tick_selector(id, now, tasks);
    case NodeKind::priority_selector:
        return tick_priority(id, now, tasks);
    case NodeKind::ranked_selector:
    case NodeKind::utility_selector:
        return tick_scored(id, now, tasks, node.kind == NodeKind::utility_selector);
    case NodeKind::scored:
        return tick_node(node.children.front(), now, tasks);
    case NodeKind::parallel:
        return tick_parallel(id, now, tasks);
    case NodeKind::parallel_complete:
        for (const NodeId child : node.children) {
            const auto result = tick_node(child, now, tasks);
            if (result != Status::running) {
                return result;
            }
        }
        return Status::running;
    case NodeKind::invert: {
        const Status result = tick_node(node.children.front(), now, tasks);
        if (result == Status::running) {
            return result;
        }
        return result == Status::success ? Status::failure : Status::success;
    }
    case NodeKind::wait:
        return now - memory.started_at >= node.parameter ? Status::success : Status::running;
    case NodeKind::repeat: {
        const Status result = tick_node(node.children.front(), now, tasks);
        if (result != Status::success) {
            return result;
        }
        // A fast child may complete at most one repetition on this simulation tick.
        return ++memory.cursor >= node.parameter ? Status::success : Status::running;
    }
    case NodeKind::subtree:
    case NodeKind::unspecified:
        break;
    }
    return Status::failure;
}

Status Runner::tick_selector(NodeId id, Tick now, Tasks& tasks) noexcept {
    const auto& node = tree_->nodes_[id];
    auto& cursor = memory_[id].cursor;
    std::optional<NodeId> prechecked;
    for (std::size_t i = 0; i < cursor; ++i) {
        const auto child = node.children[i];
        const auto& candidate = tree_->nodes_[child];
        if (candidate.kind != NodeKind::guard || !checks_lower_priority(candidate.abort_mode)) {
            continue;
        }
        const bool previously_passed = condition_values_[child];
        if (check_condition(child, now, tasks) && !previously_passed) {
            end_node(node.children[cursor], now, tasks, EndReason::aborted);
            cursor = i;
            prechecked = child;
            break;
        }
    }

    while (cursor < node.children.size()) {
        const auto child = node.children[cursor];
        const Status result = tick_node(child, now, tasks, prechecked == child);
        if (result != Status::failure) {
            return result;
        }
        ++cursor;
    }
    return Status::failure;
}

Status Runner::tick_priority(NodeId id, Tick now, Tasks& tasks) noexcept {
    const auto& node = tree_->nodes_[id];
    for (const NodeId child : node.children) {
        const auto& candidate = tree_->nodes_[child];
        const bool guarded = candidate.kind == NodeKind::guard;
        if (guarded && !check_condition(child, now, tasks)) {
            continue;
        }

        const Status result = tick_reactive_child(memory_[id], child, now, tasks, guarded);
        if (result != Status::failure) {
            return result;
        }
    }
    return Status::failure;
}

Status Runner::tick_reactive_child(
    Memory& parent, NodeId child, Tick now, Tasks& tasks, bool guard_satisfied) noexcept {
    auto& branch = parent.running_branch;
    if (branch && *branch != child) {
        end_node(*branch, now, tasks, EndReason::aborted);
        branch.reset();
    }
    const Status result = tick_node(child, now, tasks, guard_satisfied);
    branch = result == Status::running ? std::optional(child) : std::nullopt;
    return result;
}

Status Runner::tick_scored(NodeId id, Tick now, Tasks& tasks, bool refresh_scores) noexcept {
    const auto& node = tree_->nodes_[id];
    auto& memory = memory_[id];
    auto& ranking = rankings_[id];
    if (refresh_scores || memory.started_at == now) {
        ranking.clear();
        for (const auto child : node.children) {
            const auto score = tasks.score(context(child, now));
            record({.tick = now, .node = child, .kind = TraceKind::score, .score = score});
            if (score) {
                ranking.push_back({child, *score});
            }
        }
        std::ranges::sort(ranking, [](const RankedBranch& lhs, const RankedBranch& rhs) {
            if (lhs.score != rhs.score) {
                return lhs.score > rhs.score;
            }
            return lhs.node < rhs.node;
        });
    }

    while (memory.cursor < ranking.size()) {
        const auto child = ranking[memory.cursor].node;
        const auto result = refresh_scores ? tick_reactive_child(memory, child, now, tasks)
                                           : tick_node(child, now, tasks);
        if (result != Status::failure) {
            if (refresh_scores) {
                memory.cursor = 0;
            }
            return result;
        }
        ++memory.cursor;
    }
    return Status::failure;
}

Status Runner::tick_parallel(NodeId id, Tick now, Tasks& tasks) noexcept {
    const auto& node = tree_->nodes_[id];
    std::size_t succeeded = 0;
    std::size_t failed = 0;
    for (const NodeId child : node.children) {
        auto& completed = memory_[child].completed;
        const Status result = completed ? *completed : tick_node(child, now, tasks);
        if (result != Status::running) {
            completed = result;
        }
        succeeded += result == Status::success;
        failed += result == Status::failure;
    }

    if (succeeded >= node.parameter) {
        return Status::success;
    }
    if (failed > node.children.size() - node.parameter) {
        return Status::failure;
    }
    return Status::running;
}

void Runner::end_node(NodeId id, Tick now, Tasks& tasks, EndReason reason) noexcept {
    auto& memory = memory_[id];
    const auto& node = tree_->nodes_[id];
    if (memory.active) {
        for (const NodeId child : node.children) {
            end_node(child, now, tasks, EndReason::aborted);
        }
        if (node.kind == NodeKind::action) {
            tasks.end(context(id, now), reason);
        }
        record({.tick = now, .node = id, .kind = TraceKind::exit, .reason = reason});
    }
    memory = {};
}

void Runner::record(TraceEvent event) noexcept {
    if (trace_capacity_ == 0) {
        return;
    }
    if (trace_.size() == trace_capacity_) {
        trace_truncated_ = true;
        return;
    }
    trace_.push_back(event);
}

void Runner::clear_trace() noexcept {
    trace_.clear();
    trace_truncated_ = false;
}

} // namespace astra::sim::bt
