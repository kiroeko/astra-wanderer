# 匹配玩法扩展

服务端玩法可以通过 Go 的 `backend.Mode.Matchmaking` 注册 `backend.MatchPolicy`。客户端继续使用同一套匹配、取消和席位接口。数值、字符串、标签、地区和等级条件仍按[匹配协议](BACKEND.md#大厅筛选与实时更新)执行。

## 集群调度

组合节点和匹配节点在独立于租约、房间和奖励的循环中推进持久队列。匹配节点对本进程的申请会立即唤醒，其他节点写入的申请由每秒检查拾取。同一个 PostgreSQL 库内用会话级锁协调多个调度节点。房间节点可记录申请和玩家确认。确认批次保存提议时确定的下一阶段，最终确认可以从任一节点提交。匹配节点退出后，其他调度节点按同一批次、已保存计划和建房键继续。运营台可以核对节点角色，排空匹配节点会停止该节点领取匹配任务。[角色配置](CONFIGURATION.md#宿主和传输) · [重启验收](../../server/scripts/postgres_match_roles.py)

远端建房单次调用最多使用当前请求剩余时间的一半。超时后，匹配仍可在原请求预算内从 PostgreSQL 查询已公布的房间，或转向下一台合格宿主。发票继续使用同一个匹配批次，同一建房请求键只公布一间房。验收覆盖远端已提交却迟答，以及替代节点先提交后原请求才到达。[真实 HTTP 与 PostgreSQL 回归](../../server/platform/backend/late_room_rpc_postgres_test.go)

## 比较候选票据

`Compare(ctx, candidate, group)` 可以在默认条件通过后添加玩法限制。平台按候选顺序尝试将整张票据加入当前组，只有返回 `true` 才继续尝试。回调可读取票据的玩家数量、等级范围、地区、标签、属性以及成员的账号和角色 ID。组队票据保留整体入场。

例如，声明 `Mode.StringProperties` 中的 `build` 后，可让同一局只接纳使用同一构筑的票据。

```go
mode.Matchmaking.Compare = func(ctx context.Context, candidate backend.MatchTicketView, group backend.MatchGroupView) bool {
    build, hasBuild := candidate.StringProperty("build")
    firstBuild, firstHasBuild := group.Ticket(0).StringProperty("build")
    return hasBuild && firstHasBuild && build == firstBuild
}
```

比较在逐张扩展候选组时调用。回调应以当前组为输入，能够处理任意可行的前缀。应在回调返回前完成对组视图的读取。平台按地区和完整标签分桶，对查询涉及的属性建立字符串精确匹配及数值区间索引。候选以入队顺序进入搜索，入组票据两两核对硬约束。索引、候选扫描和整队搜索都接受调度上下文取消。在 PostgreSQL 给出的最多 1,024 张候选票内，每轮按固定工作预算搜索。整体预算耗尽时，同一调度进程下次从尚未尝试的票继续。候选窗口以外的排队机会和跨宿主公平性仍需负载验收。[Nakama 候选匹配源码](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/matchmaker_process.go#L56)

## 等待阶段

`matchmaking_wait_stages` 是按模式键组织的启动配置，也可在 Go 中设置 `Mode.Matchmaking.WaitStages`。

```json
{
  "matchmaking_wait_stages": {
    "expedition": [
      {"after_seconds": 0, "preferred_players": 8, "max_level_gap": 2},
      {"after_seconds": 12, "preferred_players": 6, "max_level_gap": 5},
      {"after_seconds": 24, "preferred_players": 0}
    ]
  }
}
```

首阶段从 `after_seconds: 0` 开始。后续阶段的等待秒数递增，目标人数只能降低，允许的等级差只能扩大。应在票据有效期内配置要使用的阶段。目标人数设为 `0` 表示使用申请里的最低人数。省略 `max_level_gap` 表示阶段本身不限等级差，显式设为 `0` 表示同等级。等级差按全组最高和最低角色等级计算，包括同一队伍里的成员。

例如上面的模式可接收 `min_players: 4` 的申请。等待 24 秒后，该申请接受 4 至 8 人的房间。如果另一张票刚入队，仍须满足它当前阶段的目标人数和等级差。`min_players` 省略或为 `0` 时沿用满员申请。申请指定的最低人数、最大等级差、地区、完整标签和双向属性筛选继续生效。

没有自定义阶段时，每张票入队前 8 秒优先等待满员，随后接受申请的最低人数。指定 `room_id` 的请求直接检查目标房间的权限和容量。阶段计算使用 PostgreSQL 保存的入队时间以及本轮的数据库时间，重启或由其他宿主接管时继续以原入队时间计算。[Colyseus 等待队列源码](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/rooms/QueueRoom.ts#L317)

## 选好队伍后的房间计划

`OnGroupReady(ctx, batch)` 在平台把选中的票据保存在同一个批次后运行。批次给出模式、稳定批次 ID，以及按入队时间和票据 ID 排序的票据。它可返回以下计划之一。

| 返回值 | 平台动作 |
| --- | --- |
| `MatchRoomPlan{}` | 创建默认的隐藏匹配房间。 |
| `MatchRoomPlan{RoomName: "训练营"}` | 按给定名称创建同模式的隐藏房间，使用已匹配的房间标签。 |
| `MatchRoomPlan{RoomID: id}` | 使用同模式、标签符合要求且可预留席位的已有房间。 |

平台先把计划写入 PostgreSQL，再执行建房、预留并签发票据。一个节点中断后，其他节点使用同一计划继续分配。选房和预留沿用房间权限、容量和宿主租约检查。显式提交 `room_id` 的玩家走指定房间流程。没有注册策略的玩法继续使用默认匹配流程。

## 执行和重试约定

同一玩法的宿主应部署相同策略。回调只读取给定数据并计算结果，外部写入和房间分配由平台负责。已提交计划前，故障恢复可能在另一节点重复调用同一个批次，应为相同输入产生相同结果。

比较和房间计划每次分别有 50 和 100 毫秒预算，每个宿主同一玩法同时运行一个策略调用。应用代码应响应上下文取消。超过预算的调用结果失效，卡住的调用占用其玩法的执行槽，其他玩法可以继续处理。回调在服务端匹配控制流程执行。

比较失败时，票据保持排队。房间计划返回普通错误或超时后，平台延迟两秒尝试同一个批次。返回 `backend.ErrMatchGroupRejected`、返回无效计划或发生 panic 时，该批次变为 `failed`，客户端可取消后重新排队。

在计划落库前，客户端可以取消自己的票据，批次中的其他票据回到原队列并保留原入队时间。新选中的组使用新的批次 ID。计划开始分配席位后，取消服从原有的席位分配规则。

## 匹配确认

在启动配置中设置 `"matchmaking_confirmation_seconds":{"arena":15}`，或由玩法设置 `Mode.Matchmaking.ConfirmationTimeout`，即可为自动匹配启用确认。可用时长为 1 至 120 秒。缺省和 0 表示立即分配。指定 `room_id` 的请求直接走房间预留流程。集群中承担同一模式的宿主应部署相同配置。

选中一组后，`GET /v1/matchmaking/current` 返回 `state: "confirming"` 和 `confirmation`。确认结果包含批次 `id`、截止时间 `deadline`、本组人数 `players`、已确认人数 `accepted` 和当前账号是否确认 `confirmed`。原票据的 `id` 和 `players` 仍表示当前票据及其队伍人数。截止时间按数据库时间计算，最晚为本批任意票据的原到期时间。已有的 SSE `matchmaking` 事件提示重新读取状态。

每位成员调用 `POST /v1/matchmaking/tickets/{ticket}/confirmations/{confirmation}`，提交 `{"accept":true}` 或 `{"accept":false}`。票据和批次 ID 必须匹配当前账号，队长和队员各自作答。确认请求可发往任一宿主。重复确认复用已记录的结果，新的匹配提议会生成新批次 ID。C# 客户端使用 `DecideMatchConfirmationAsync`。

| 情况 | 平台处理 |
| --- | --- |
| 全员确认 | 进入房间计划与席位分配流程，随后可读取入场票据。 |
| 一人拒绝 | 拒绝者整张票据变为 `failed`，`failure` 为 `confirmation_declined`。其他票据保留原入队时间和到期时间，回到等待队列。 |
| 截止时间到达 | 拥有未确认成员的整张票据变为 `failed`，`failure` 为 `confirmation_timeout`。整张票据的成员均已确认时，票据可回到原队列。 |
| 截止前删除本人票据 | 移除整张票据，批次中的其他票据回到等待队列。 |

再次排队前可删除失败票据。回到队列的票据会重新确认下一批次。房间计划、建房和预留均在全员确认后开始。确认可能收到 `410 confirmation_expired`；对已被移除或已进入另一批次的旧提议请求会返回 `404`。
