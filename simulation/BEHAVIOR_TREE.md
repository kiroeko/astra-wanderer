# 行为树

`bt::Tree` 保存编译后的树定义，多只 NPC 可以共享它。每只 NPC 创建一个 `bt::Runner`，持有自己的节点进度、黑板和运行记录。调用方传入模拟 tick 以及负责该 NPC 的 `bt::Tasks`，由任务代码查询世界状态、发出移动或攻击意图。

## 输入协议 v1

行为树和属性系统采用类似的输入边界。属性目录声明 Buff 可以引用的字段及类型，任务目录声明行为树可以引用的任务及参数类型。模拟库接收任务目录和解析好的树配置，校验并编译成可复用的 `Tree`。配置按项目的 v1 约定维护。[数据协议](PROTOCOL.md)

| 输入 | 提供方 | 内容 |
| --- | --- | --- |
| `TaskCatalog` | 玩法程序 | 任务名、用于 C++ 调用的 ID、任务种类（`action`、`condition` 或 `score`）和参数声明。参数声明包括名字、类型、可选默认值以及是否必须绑定到变量。对应的 `Tasks` 实现负责执行这些任务。 |
| `TreeDescription` | 策划配置经适配层转换 | `root` 描述执行结构，`variables` 声明每个 NPC 的变量，`subtrees` 描述可按名复用的分支。节点按名字引用目录中的任务，并提供参数。 |

NPC 模板里的行为引用由上游解析。调用方把选中的树和 NPC 实例关联，同一份树可编译一次，每个 NPC 创建自己的 `Runner`。树的顺序、选择、等待和并行规则可以先独立定义。玩法提供新的动作、条件或评分时，在目录中登记它的名字和参数，配置就能引用它。

### 数据形状

下例用 JSON 表示输入形状。`version` 和 `tree` 属于外层记录，适配层将 `tree` 转为 `TreeDescription`。`root` 必填，`variables` 和 `subtrees` 可省略。每个节点用 `kind` 指定种类，按节点规则填写 `children`、`parameter` 或 `abort_mode`。具名任务的 `task` 使用目录中的名字。参数项用 `name` 加一个 `literal` 或 `variable` 表示字面量或黑板引用，对应 C++ 的 `Value` 和 `VariableReference`。

```json
{
  "version": 1,
  "tree": {
    "variables": [{"name": "enemy", "type": "actor"}],
    "root": {
      "kind": "sequence",
      "children": [
        {
          "kind": "action",
          "task": "find_target",
          "arguments": [
            {"name": "radius", "literal": 3000},
            {"name": "target", "variable": "enemy"}
          ]
        },
        {
          "kind": "subtree",
          "subtree": "chase",
          "variables": [{"local": "target", "parent": "enemy"}]
        }
      ]
    },
    "subtrees": [
      {
        "name": "chase",
        "root": {
          "kind": "action",
          "task": "pursue",
          "arguments": [{"name": "target", "variable": "target"}]
        }
      }
    ]
  }
}
```

### 校验与 C++ 入口

- 名字区分大小写，任务名在目录内唯一。初始化时校验任务种类、未知或重复的名字、参数类型、缺少的必填参数和无效的节点结构。配置错误使用带说明的 `std::invalid_argument`。
- 黑板以 `name` 和 `type` 声明变量，可省略 `initial` 表示初始为空。类型为 `integer`、`decimal`、`boolean`、`string`、`actor` 和 `position`。前四种沿用属性协议的值表示。`actor` 在运行时使用当前 ActorStore 的 `ActorId`，持久化角色引用由适配层解析。`position` 使用整型 `x`、`z` 坐标。`Blackboard::set()` 校验类型，失败返回 `false`。`clear()` 清空当前 NPC 中的该值。
- 参数可以是同类型字面量，也可以引用黑板变量。`TaskContext::argument()` 读取绑定后的值。参数绑定到变量时可以用 `write_argument()` 写入。`requires_variable` 声明该参数必须绑定到可写变量。
- `subtree` 按名引用已有定义，每处引用都生成独立的节点和运行进度。引用可用 `variables` 把子树内的变量名映射到调用方的变量。引用展开时拒绝循环，绑定时校验映射后的类型。

对应的 C++ 输入如下。演示目录中的 `find_target` 会读取配置的半径，并把找到的 `ActorId` 写入 `target`。子树里的 `pursue` 通过参数绑定读取同一个变量。

```cpp
namespace bt = astra::sim::bt;

const bt::TaskCatalog tasks({
    {"find_target", 1, bt::TaskKind::action, {
        {.name = "radius", .type = bt::ValueType::integer},
        {.name = "target", .type = bt::ValueType::actor, .requires_variable = true},
    }},
    {"pursue", 2, bt::TaskKind::action, {{"target", bt::ValueType::actor}}},
});
const bt::TreeDescription description{
    .root = {.kind = bt::NodeKind::sequence, .children = {
        {.kind = bt::NodeKind::action, .task = "find_target",
         .arguments = {{"radius", bt::Value{3000}}, {"target", bt::VariableReference{"enemy"}}}},
        {.kind = bt::NodeKind::subtree, .subtree = "chase", .variables = {{"target", "enemy"}}},
    }},
    .variables = {{"enemy", bt::ValueType::actor}},
    .subtrees = {{
        .name = "chase",
        .root = {.kind = bt::NodeKind::action, .task = "pursue",
                 .arguments = {{"target", bt::VariableReference{"target"}}}},
    }},
};
const auto tree = std::make_shared<const bt::Tree>(description, tasks);
bt::Runner npc(tree, 64);
```

### NPC 实例输入

上游将 NPC 的行为引用解析成一份已编译的 `Tree`，再通过 `RunnerDescription` 传入该树和该实例的 `initial_variables`。执行器先读取树声明的初值，再应用实例里按名提供的值。省略某个变量时采用树的初值，提供空值时清空该实例的变量。未知名字、重复条目或类型不符会拒绝整次初始化。

实例数据的 `initial_variables` 条目由 `name` 和 `value` 组成，`value` 按树里声明的类型解码。假设树声明了坐标变量 `patrol_origin` 和 Actor 变量 `last_target`，实例可提供以下值。

```json
{
  "initial_variables": [
    {"name": "patrol_origin", "value": {"x": 700, "z": 0}},
    {"name": "last_target", "value": null}
  ]
}
```

在 C++ 中，每个条目转为 `VariableValue`，其中 `null` 对应 `std::nullopt`。同一棵树可以服务初值不同的 NPC，任务从第一次 tick 起就会读取各自的变量。

## tick、分支和退出顺序

每次 `Runner::tick(tick, tasks)` 要求 tick 递增。动作进入时调用一次 `Tasks::start()`，执行中由 `update()` 返回 `running`、`success` 或 `failure`。动作完成或退出时调用 `end()`，携带成功、失败或 `aborted` 的原因。`Runner::abort()` 可在当前 tick 结束所有正在运行的分支。需要停止跨 tick 的动作时，由拥有该动作的任务在 `end()` 中向对应玩法系统提交取消请求。

| 节点 | 顺序与结束条件 |
| --- | --- |
| `sequence`、`selector` | 按声明顺序执行。当前子节点尚在运行时，下次 tick 继续该节点。 |
| `guard` | 检查具名条件。默认 `self`，运行期间条件变为假时中断自己的子树。`none` 只在进入时检查。 |
| `guard` 的 `lower_priority`、`both` | 放在普通 `selector` 的直接子分支。在右侧分支运行时复查左侧条件，条件从假变真时先结束旧分支，再运行新的候选。`both` 同时启用自身复查。 |
| `priority_selector` | 每 tick 按声明顺序复查每个候选的 `guard`，在新候选执行前结束原来运行的分支。可在末尾加无条件回退。 |
| `ranked_selector`、`utility_selector` | 每个分支以 `scored` 节点指定评分任务。前者进入时评分，后者每 tick 评分，可以抢占旧分支。大分优先，同分按声明顺序。评分返回空值表示此候选不可用。 |
| `parallel` | 按声明顺序推进本 tick 的各未完成子节点，再根据成功数判断是否达到阈值。若已无法达到阈值则失败。完成后中断仍在运行的子节点。`parameter` 为成功阈值。 |
| `parallel_complete` | 按声明顺序推进子节点，遇到本 tick 首个成功或失败就返回其结果，清理尚在运行的分支。 |
| `invert`、`wait`、`repeat` | 分别反转结束结果、等待经过的 tick 数和重复成功动作。`parameter` 给出等待时长或重复次数。重复每个 tick 最多完成一次。 |

条件与评分回调按表中的规则执行，可从黑板和世界查询。确定性重放使用相同的树定义、黑板初值、任务代码和按序输入。

## 对打原型和运行记录

`ArenaDescription.npc_behavior` 接收 `TreeDescription`，`npc_initial_variables` 提供 NPC 实例的初值。原型注册了 `can_fight`、`winding_up` 和 `in_range` 三个条件，以及 `hold_position`、`attack` 和 `pursue` 三个动作。省略树配置时使用原型的近战树。每 tick 的执行阶段见 [对打原型的 tick 顺序](README.md#对打原型的-tick-顺序)。

给 `Runner` 配置正的记录容量，或在对打原型中设置 `ArenaDescription.npc_trace_capacity`，即可读取最近一次 tick 的记录。`trace()` 提供节点进入、条件结果、评分、节点结果和退出原因，`active(node)` 可查询当前活动节点，`tree().task_name(node)` 可把具名配置的节点 ID 映射到任务名。对打原型通过 `Arena::npc_behavior()` 提供只读访问。容量满时 `trace_truncated()` 报告本 tick 的记录已截断，节点继续正常运行。
