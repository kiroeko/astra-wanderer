#include <astra/sim/behavior_tree.hpp>

#include <algorithm>
#include <array>
#include <cstdlib>
#include <iostream>
#include <stdexcept>
#include <string_view>

namespace {

using astra::sim::Tick;
using astra::sim::ActorId;
using namespace astra::sim::bt;

void require(bool condition, std::string_view message) {
    if (!condition) {
        std::cerr << message << '\n';
        std::exit(EXIT_FAILURE);
    }
}

enum class CallKind { start, update, end };

struct Call {
    CallKind kind;
    TaskId task;
    EndReason reason{};

    bool operator==(const Call&) const = default;
};

class TestTasks final : public Tasks {
public:
    TestTasks() {
        outcomes.fill(Status::running);
        calls.reserve(64);
    }

    bool test(TaskContext context) const noexcept override { return conditions[context.task]; }
    std::optional<std::int32_t> score(TaskContext context) const noexcept override {
        if (const auto* value = std::get_if<std::int32_t>(context.argument("value"))) {
            return *value;
        }
        return scores[context.task];
    }

    Status update(TaskContext context) noexcept override {
        calls.push_back({CallKind::update, context.task});
        return outcomes[context.task];
    }

    void start(TaskContext context) noexcept override { calls.push_back({CallKind::start, context.task}); }

    void end(TaskContext context, EndReason reason) noexcept override {
        calls.push_back({CallKind::end, context.task, reason});
    }

    [[nodiscard]] auto starts(TaskId task) const {
        return std::ranges::count(calls, Call{CallKind::start, task});
    }

    std::array<bool, 5> conditions{};
    std::array<Status, 5> outcomes{};
    std::array<std::optional<std::int32_t>, 5> scores{};
    std::vector<Call> calls;
};

void sequence_and_selector_resume() {
    TestTasks tasks;
    Runner runner(std::make_shared<const Tree>(Node::selector({
        Node::sequence({Node::condition(0), Node::action(1)}),
        Node::action(2),
    })));

    require(runner.tick(1, tasks) == Status::running && tasks.starts(1) == 0 && tasks.starts(2) == 1,
            "A failed sequence condition must skip its action and enter the fallback.");
    tasks.conditions[0] = true;
    require(runner.tick(2, tasks) == Status::running && tasks.starts(2) == 1 && tasks.starts(1) == 0,
            "A stateful selector must resume its running child.");
    tasks.outcomes[2] = Status::success;
    require(runner.tick(3, tasks) == Status::success && tasks.calls.back() == Call{CallKind::end, 2, EndReason::success},
            "Successful completion must end the action once.");
    require(runner.tick(4, tasks) == Status::running && tasks.starts(1) == 1,
            "After completion, the next run must start from the initial branch.");
    tasks.conditions[0] = false;
    tasks.outcomes[1] = Status::success;
    require(runner.tick(5, tasks) == Status::success, "A sequence must resume rather than restart completed children.");
}

void priority_preemption_and_independent_agents() {
    const auto tree = std::make_shared<const Tree>(Node::guard(0, Node::priority_selector({
        Node::guard(1, Node::action(2)), Node::action(3),
    })));
    Runner first(tree);
    Runner second(tree);
    TestTasks first_tasks;
    TestTasks second_tasks;
    first_tasks.conditions[0] = true;
    second_tasks.conditions[0] = true;
    second_tasks.conditions[1] = true;

    require(first.tick(1, first_tasks) == Status::running && first_tasks.starts(3) == 1,
            "The first agent must start its fallback action.");
    require(second.tick(1, second_tasks) == Status::running && second_tasks.starts(2) == 1,
            "The other agent must use its own conditions and progress.");

    first_tasks.conditions[1] = true;
    require(first.tick(2, first_tasks) == Status::running && first_tasks.calls[2] == Call{CallKind::end, 3, EndReason::aborted}
                && first_tasks.calls[3] == Call{CallKind::start, 2},
            "A newly eligible higher-priority branch must abort the previous action before starting.");
    require(first.tick(3, first_tasks) == Status::running && first_tasks.starts(2) == 1,
            "A continuing higher-priority action must keep its progress.");
    first_tasks.conditions[0] = false;
    require(first.tick(4, first_tasks) == Status::failure &&
                first_tasks.calls.back() == Call{CallKind::end, 2, EndReason::aborted},
            "A guard that stops passing must abort its running subtree.");

    require(second.tick(2, second_tasks) == Status::running && second_tasks.starts(2) == 1,
            "Aborting a tree must not affect another runner of the same definition.");
    second.abort(2, second_tasks);
    second.abort(2, second_tasks);
    const auto finish = Call{CallKind::end, 2, EndReason::aborted};
    require(std::ranges::count(second_tasks.calls, finish) == 1, "Explicit abort must clean up an action once.");
}

void parallel_keeps_completed_children() {
    TestTasks tasks;
    tasks.outcomes[1] = Status::success;
    Runner runner(std::make_shared<const Tree>(Node::parallel({
        Node::action(1), Node::action(2), Node::action(3),
    }, 2)));

    require(runner.tick(1, tasks) == Status::running, "Parallel must wait for its success threshold.");
    tasks.outcomes[2] = Status::success;
    require(runner.tick(2, tasks) == Status::success && tasks.starts(1) == 1 && tasks.starts(2) == 1,
            "Completed parallel children must not restart while siblings are running.");
    require(tasks.calls.back() == Call{CallKind::end, 3, EndReason::aborted},
            "Parallel must abort remaining work when its result is decided.");
}

void waits_repeats_and_inversion() {
    TestTasks tasks;
    tasks.outcomes[1] = Status::success;
    Runner runner(std::make_shared<const Tree>(Node::sequence({
        Node::invert(Node::condition(0)), Node::wait(2), Node::repeat(Node::action(1), 3),
    })));

    require(runner.tick(7, tasks) == Status::running && runner.tick(8, tasks) == Status::running && tasks.starts(1) == 0,
            "A wait must use elapsed simulation ticks.");
    require(runner.tick(9, tasks) == Status::running && tasks.starts(1) == 1,
            "A repeating action must run at most once per simulation tick.");
    require(runner.tick(10, tasks) == Status::running && runner.tick(11, tasks) == Status::success && tasks.starts(1) == 3,
            "The sequence must complete after the specified number of repetitions.");

    try {
        (void)runner.tick(11, tasks);
        require(false, "Duplicate simulation ticks must be rejected.");
    } catch (const std::invalid_argument&) {
        require(tasks.starts(1) == 3, "An invalid tick must not run any action.");
    }
}

void guard_abort_modes() {
    for (const auto mode : {AbortMode::none, AbortMode::self, AbortMode::lower_priority, AbortMode::both}) {
        TestTasks tasks;
        Runner runner(std::make_shared<const Tree>(Node::selector({
            Node::guard(0, Node::action(1), mode), Node::action(2),
        })));
        const bool monitors_higher = mode == AbortMode::lower_priority || mode == AbortMode::both;
        const bool monitors_self = mode == AbortMode::self || mode == AbortMode::both;

        require(runner.tick(1, tasks) == Status::running && tasks.starts(2) == 1,
                "An initially ineligible guard must enter the fallback.");
        tasks.conditions[0] = true;
        require(runner.tick(2, tasks) == Status::running && tasks.starts(1) == (monitors_higher ? 1 : 0),
                "Only a lower-priority observer can preempt the fallback.");
        if (monitors_higher) {
            require(tasks.calls[2] == Call{CallKind::end, 2, EndReason::aborted} &&
                        tasks.calls[3] == Call{CallKind::start, 1},
                    "Preemption must clean up the previous branch before starting the replacement.");
        } else {
            tasks.outcomes[2] = Status::success;
            require(runner.tick(3, tasks) == Status::success && runner.tick(4, tasks) == Status::running,
                    "An ordinary traversal must enter the guard after the previous run ends.");
            tasks.outcomes[2] = Status::running;
        }

        tasks.conditions[0] = false;
        const auto abort = Call{CallKind::end, 1, EndReason::aborted};
        require(runner.tick(5, tasks) == Status::running && std::ranges::count(tasks.calls, abort) == (monitors_self ? 1 : 0),
                "Only a self observer should cancel a running branch when its condition becomes false.");
    }
}

void lower_priority_observes_condition_changes() {
    TestTasks tasks;
    tasks.outcomes[1] = Status::failure;
    Runner runner(std::make_shared<const Tree>(Node::selector({
        Node::guard(0, Node::action(1), AbortMode::lower_priority), Node::action(2),
    })));
    require(runner.tick(1, tasks) == Status::running, "The fallback must start while the guard is false.");
    tasks.conditions[0] = true;
    require(runner.tick(2, tasks) == Status::running && tasks.starts(1) == 1 && tasks.starts(2) == 2,
            "A newly available branch can fail and select the fallback again.");
    require(runner.tick(3, tasks) == Status::running && tasks.starts(1) == 1 && tasks.starts(2) == 2,
            "An unchanged true guard must not repeatedly restart the fallback.");
}

void scored_selectors() {
    const std::vector branches{Node::scored(1, Node::action(1)), Node::scored(2, Node::action(2))};
    TestTasks fixed_tasks;
    fixed_tasks.scores[1] = 10;
    fixed_tasks.scores[2] = 10;
    Runner ranked(std::make_shared<const Tree>(Node::ranked_selector(branches)));
    require(ranked.tick(1, fixed_tasks) == Status::running && fixed_tasks.starts(1) == 1,
            "Equal scores must keep declaration order.");
    fixed_tasks.scores[2] = 30;
    require(ranked.tick(2, fixed_tasks) == Status::running && fixed_tasks.starts(2) == 0,
            "A ranked selector must keep the order from entry.");

    const TaskCatalog catalog({
        {"score", 0, TaskKind::score, {{"value", ValueType::integer}}},
        {"first", 1, TaskKind::action},
        {"second", 2, TaskKind::action},
    });
    const TreeDescription configured_utility{
        .root = {.kind = NodeKind::utility_selector, .children = {
            {.kind = NodeKind::scored, .task = "score", .arguments = {{"value", VariableReference{"left"}}},
             .children = {{.kind = NodeKind::action, .task = "first"}}},
            {.kind = NodeKind::scored, .task = "score", .arguments = {{"value", VariableReference{"right"}}},
             .children = {{.kind = NodeKind::action, .task = "second"}}},
        }},
        .variables = {{"left", ValueType::integer, Value{10}}, {"right", ValueType::integer, Value{0}}},
    };
    const auto utility_tree = std::make_shared<const Tree>(configured_utility, catalog);
    TestTasks reactive_tasks;
    Runner utility(utility_tree, 64);
    TestTasks variant_tasks;
    Runner variant(RunnerDescription{
        .tree = utility_tree,
        .initial_variables = {{"left", std::nullopt}, {"right", Value{30}}},
    });
    require(variant.blackboard().get("left") == nullptr && variant.tick(1, variant_tasks) == Status::running &&
                variant_tasks.starts(1) == 0 && variant_tasks.starts(2) == 1,
            "An NPC's initial values must drive its decisions from its first tick.");
    require(utility.tick(1, reactive_tasks) == Status::running && reactive_tasks.starts(1) == 1,
            "An NPC using the same tree without overrides must keep its template defaults.");
    require(utility.blackboard().set("right", 30), "The score must be writable through the blackboard.");
    require(utility.tick(2, reactive_tasks) == Status::running &&
                reactive_tasks.calls[2] == Call{CallKind::end, 1, EndReason::aborted} &&
                reactive_tasks.calls[3] == Call{CallKind::start, 2},
            "A new utility winner must preempt the old action in the same tick.");
    require(std::ranges::any_of(utility.trace(), [](const TraceEvent& event) {
        return event.kind == TraceKind::score && event.score == 30;
    }), "The trace must show evaluated utility scores.");
    require(utility.blackboard().clear("left") && utility.blackboard().clear("right"),
            "Scored branches can become unavailable when their variables are cleared.");
    require(utility.tick(3, reactive_tasks) == Status::failure &&
                reactive_tasks.calls.back() == Call{CallKind::end, 2, EndReason::aborted},
            "An unavailable branch must stop when no scored alternative remains.");
}

void parallel_complete_uses_first_result() {
    TestTasks tasks;
    tasks.outcomes[2] = Status::failure;
    tasks.outcomes[3] = Status::success;
    Runner runner(std::make_shared<const Tree>(
        Node::parallel_complete({Node::action(1), Node::action(2), Node::action(3)})));
    require(runner.tick(1, tasks) == Status::failure && tasks.starts(3) == 0 &&
                tasks.calls.back() == Call{CallKind::end, 1, EndReason::aborted},
            "Parallel Complete must use the first completed result and abort running siblings.");
}

class ConfiguredTasks final : public Tasks {
public:
    bool test(TaskContext context) const noexcept override {
        return context.argument("target") != nullptr;
    }

    Status update(TaskContext context) noexcept override {
        const auto* actor = context.argument("actor");
        return actor && !context.write_argument("actor", ActorId{99}) &&
                       context.write_argument("target", *actor) ? Status::success : Status::failure;
    }
};

TaskCatalog configured_tasks() {
    return TaskCatalog({
        {"remember_target", 1, TaskKind::action, {
            {"target", ValueType::actor, {}, true}, {"actor", ValueType::actor, Value{ActorId{7}}},
        }},
        {"has_target", 2, TaskKind::condition, {{"target", ValueType::actor}}},
    });
}

TreeDescription reusable_target_tree() {
    return {
        .root = {.kind = NodeKind::sequence, .children = {
            {.kind = NodeKind::subtree, .subtree = "find", .variables = {{"target", "first"}}},
            {.kind = NodeKind::subtree, .subtree = "find", .variables = {{"target", "second"}}},
            {.kind = NodeKind::condition, .task = "has_target", .arguments = {{"target", VariableReference{"first"}}}},
        }},
        .variables = {{"first", ValueType::actor}, {"second", ValueType::actor}, {"alerted", ValueType::boolean, Value{false}}},
        .subtrees = {{
            .name = "find",
            .root = {.kind = NodeKind::action, .task = "remember_target",
                     .arguments = {{"target", VariableReference{"target"}}}},
        }},
    };
}

void configured_tasks_and_blackboards() {
    const auto tree = std::make_shared<const Tree>(reusable_target_tree(), configured_tasks());
    Runner first(tree, 32);
    Runner second(tree, 32);
    ConfiguredTasks tasks;
    require(first.tick(10, tasks) == Status::success, "A named subtree must run with bound, typed arguments.");
    const auto* first_target = first.blackboard().get("first");
    const auto* second_target = first.blackboard().get("second");
    require(first_target && *first_target == Value{ActorId{7}} && second_target && *second_target == *first_target &&
                second.blackboard().get("first") == nullptr,
            "Subtree arguments must write their mapped variables without changing another NPC's board.");
    require(!first.blackboard().set("first", true) && !first.blackboard().set("unknown", true),
            "Runtime writes must reject the wrong type and unknown variable.");
    require(second.tick(10, tasks) == Status::success && std::ranges::equal(first.trace(), second.trace()),
            "The same configuration and inputs must produce the same tree trace.");
    require(tree->task_name(1) == "remember_target" && tree->task_name(2) == "remember_target" &&
                !first.active(1) && !first.trace_truncated(),
            "Subtree references must get distinct node IDs and finished nodes must be observable.");
    require(first.blackboard().clear("first") && !first.blackboard().get("first") && second.blackboard().get("first"),
            "Clearing a value must affect only the current instance.");

    Runner bounded(tree, 1);
    require(bounded.tick(10, tasks) == Status::success && bounded.trace_truncated() && bounded.trace().size() == 1,
            "Trace capacity must bound recording without changing execution.");
}

void invalid_tree_definitions() {
    const auto catalog = configured_tasks();
    const auto expect_invalid = [&](TreeDescription description, std::string_view expected) {
        try {
            const Tree invalid(description, catalog);
        } catch (const std::invalid_argument& error) {
            require(std::string_view(error.what()).find(expected) != std::string_view::npos,
                    "A configuration diagnostic must identify the invalid reference or binding.");
            return;
        }
        require(false, "An invalid behavior configuration must be rejected at compilation.");
    };

    auto description = reusable_target_tree();
    description.variables[0].type = ValueType::unspecified;
    expect_invalid(description, "Invalid initial value or type for behavior variable: first");
    description.variables[0].type = ValueType::actor;
    description.subtrees[0].root.task = "unknown";
    expect_invalid(description, "unknown");
    description.subtrees[0].root.task = "has_target";
    expect_invalid(description, "kind mismatch");
    description.subtrees[0].root.task = "remember_target";
    description.root.children[0].variables[0].parent = "alerted";
    expect_invalid(description, "type mismatch");
    description.root.children[0].variables[0].parent = "first";
    description.subtrees[0].root.arguments.clear();
    expect_invalid(description, "Missing behavior argument");
    description.subtrees[0].root = {.kind = NodeKind::subtree, .subtree = "find"};
    expect_invalid(description, "Cyclic behavior subtree");
}

void invalid_instance_variables() {
    const auto tree = std::make_shared<const Tree>(reusable_target_tree(), configured_tasks());
    const auto expect_invalid = [&](const std::vector<VariableValue>& initial, std::string_view expected) {
        try {
            const Runner invalid(RunnerDescription{.tree = tree, .initial_variables = initial});
        } catch (const std::invalid_argument& error) {
            require(std::string_view(error.what()).find(expected) != std::string_view::npos,
                    "An invalid initial value must identify the offending variable.");
            return;
        }
        require(false, "Invalid overrides must be rejected before a runner can execute.");
    };
    expect_invalid({{"missing", Value{0}}}, "Unknown behavior initial variable: missing");
    expect_invalid({{"first", Value{true}}}, "Behavior initial variable type mismatch: first");
    expect_invalid({{"first", Value{ActorId{1}}}, {"first", std::nullopt}}, "repeated name: first");
    const Runner default_instance(tree);
    const auto* value = default_instance.blackboard().get("alerted");
    require(value && *value == Value{false}, "Invalid initialization must preserve the shared tree's defaults.");
}

} // namespace

int main() {
    sequence_and_selector_resume();
    priority_preemption_and_independent_agents();
    parallel_keeps_completed_children();
    waits_repeats_and_inversion();
    guard_abort_modes();
    lower_priority_observes_condition_changes();
    scored_selectors();
    parallel_complete_uses_first_result();
    configured_tasks_and_blackboards();
    invalid_tree_definitions();
    invalid_instance_variables();
    std::cout << "Astra behavior-tree checks passed.\n";
}
