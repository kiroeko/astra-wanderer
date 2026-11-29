# 匹配玩法扩展

匹配服务持有票据、匹配队列游标、确认票数、分房重试和最终席位回执。它通过 PostgreSQL 协调入口和匹配工作宿主。后端按各玩法策略选人并请求房间宿主分配席位，席位结果与匹配通知修订一起提交。[匹配服务](../../server/platform/services/rooms/matchmaking) · [跨宿主回归](../../server/platform/backend/match_scheduler_postgres_test.go)

服务端玩法可以通过 Go 的 `backend.Mode.Matchmaking` 注册 `backend.MatchPolicy`。客户端继续使用同一套匹配、取消和席位接口。数值、字符串、标签、地区和等级条件仍按[匹配协议](BACKEND.md#大厅筛选与实时更新)执行。

## 集群调度

组合节点和匹配节点在独立于租约、房间和奖励的循环中推进持久队列。本进程有新申请时可唤醒调度，其他节点写入的申请由每秒检查拾取。每个调度宿主可同时处理最多四种玩法，每种玩法单轮由到期续配和新分组共同使用最多四次处理机会。调度先按到期顺序处理最多两个已有批次，再搜索新分组，新分组未用完的配额继续用于续配。同库节点以玩法为单位协调搜索和分房。处理票据入队、取消、队伍变化和批次状态时仍使用共同的短操作锁。等待远端分房只占用该玩法及一个调度工作槽。[角色配置](CONFIGURATION.md#宿主和传输) · [争用回归](../../server/platform/backend/match_load_postgres_test.go)

房间节点可记录申请和玩家确认。确认批次保存提议时确定的下一阶段，最终确认可以从任一节点提交。匹配节点退出后，其他调度节点按同一批次、已保存计划和建房键继续。运营台可以核对节点角色，排空匹配节点会停止该节点领取匹配任务。[重启验收](../../server/scripts/postgres_match_roles.py)

自动建房需要可接收该玩法且通过选址限制的宿主。如果暂时没有合格宿主，已确认的批次继续等待，每次分配失败后延迟两秒再试。新宿主可以服务该玩法后，调度继续原批次，玩家可以用 `GET /v1/matchmaking/current` 读取进展。分配前沿用申请的到期时间，长时间断供仍可能使票据到期。[队列设置](CONFIGURATION.md#运行时设置) · [宿主回补验收](../../server/scripts/postgres_match_roles.py)

远端建房单次调用最多使用当前请求剩余时间的一半。超时后，匹配仍可在原请求预算内从 PostgreSQL 查询已公布的房间，或转向下一台合格宿主。发票继续使用同一个匹配批次，同一建房请求键只公布一间房。若席位已预留且仍有效，预留回应丢失后的续配取回原票和原到期时间，完成状态和玩家通知只写入一次。[真实 HTTP 与 PostgreSQL 回归](../../server/platform/backend/late_room_rpc_postgres_test.go)

回补验收让独立匹配节点、仅支持农场的房间宿主和已排空的演武场宿主保持在线，核对三个已确认批次在断供期间继续重试。新增演武场宿主就绪后，本机两轮分别在 3.25 秒和 3.50 秒取得全部票据。六名 C# 客户端通过 GNS 进入三个原批次对应的房间，并收到持续推进的权威快照。另用 PostgreSQL 固定单轮边界，核对四个已确认批次可在一轮续配，以及新申请与积压同时存在时两类都会推进。[独立进程验收](../../server/scripts/postgres_match_roles.py) · [单轮调度回归](../../server/platform/backend/match_scheduler_postgres_test.go)

Windows 本机可用以下命令复验，原生桥使用 `server/out/bridge/Release/astra_native.dll`，也可用 `--native` 指定。

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --match-roles -- github.com/kiroeko/astra-wanderer/server/platform/backend '-run=^TestPostgres(MatchSchedulerBalancesConfirmedBacklogAndFreshGroups|ConfirmedAutoRoomLostReservationResponse)$'
```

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

比较在逐张扩展候选组时调用。回调应以当前组为输入，能够处理任意可行的前缀。应在回调返回前完成对组视图的读取。平台按地区和完整标签分桶，对查询涉及的属性建立字符串精确匹配及数值区间索引。候选以入队顺序进入搜索，入组票据两两核对硬约束。索引、候选扫描和整队搜索都接受调度上下文取消。[Nakama 候选匹配源码](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/matchmaker_process.go#L56)

同一玩法的完整排队快照最多包含 4,096 张票，队列两端可互作候选。每种玩法另有候选扫描和组合搜索预算。预算用完时将下一个待选位置写回 PostgreSQL，另一宿主能从该位置接手。规模较大的队列成功找到分组后也推进位置。单轮搜索只探索预算内的组合，复杂条件的票据可能要等几轮。运营配置的 `matchmaking.queue_limit` 按玩法计算活跃票，含排队、待确认和正在分房的票据。[队列设置](CONFIGURATION.md#运行时设置)

## 一轮选择多组

`MatchPolicy.Group(ctx, batch)` 可以接管同一玩法的自动分组。调度器提供最多 4,096 张仍在排队的票、数据库时间、房间容量以及本轮剩余的组数配额。每张票包含原入队时间、到期时间、属性、成员及等待阶段生效后的最低人数和等级差。回调返回一组或多组票据 ID，每组对应一个房间。返回空结果可以继续等待。指定 `room_id` 的申请继续走目标房间流程。

平台验证所有组后统一认领。组之间和组内均不得重复使用票据。各组仍须满足整队、容量、地区、标签、等待阶段、等级差和双向属性筛选。如果还登记了 `Compare`，按原入队顺序验证逐张加入的限制。无效输出、超时或认领时出现最后一张票过期、被取消的竞态，均不会消耗该轮的其他票据。合法批次提交后沿用原来的确认、房间计划和分配流程，可由另一宿主接手。

整个回调和结果校验共用 50 毫秒预算。每次成功处理均把候选列表的起点向前推进一张，另一宿主从 PostgreSQL 保存的起点继续。候选依然包含整条队列，自定义策略可用 `CreatedAt` 等字段保留先到优先或评估等待时长。队列原有的匿名等待指标可用于核对不同玩法的排队体验。 [Nakama 批次处理接口](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go.go#L3551) · [跨宿主与事务回归](../../server/platform/backend/match_group_postgres_test.go)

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

## 队列监控

玩家通过 `GET /v1/matchmaking/queues` 或 C# SDK 的 `MatchQueuesAsync` 读取匿名队列摘要。每种玩法给出 `queued_groups`、正在确认或分房的 `in_flight_groups`，以及 `oldest_queue_seconds`。最后一项在队列为空时为 `null`。节点最多缓存一秒，并返回 `sampled_at`。

运营台「匹配队列」通过 `GET /v1/admin/matchmaking/queues?node={id}` 读取指定节点，要求 `metrics.read`。队列规模来自共享 PostgreSQL。延迟按处理节点统计，窗口约五分钟，展示样本数和 P50、P95、P99 桶上界。匹配等待从入队计到成功发票，直接加入指定房间的请求不计；取消延迟只统计真正删除票据的操作。[指标实现](../../server/platform/backend/match_queue_stats.go)

Prometheus 可按 `mode` 和 `le` 汇总各节点的 `astra_matchmaking_wait_seconds` 和 `astra_matchmaking_cancel_latency_seconds` 直方图。`astra_matchmaking_queued_groups`、`astra_matchmaking_in_flight_groups` 和 `astra_matchmaking_oldest_queued_seconds` 是每个节点对同一共享队列的观测，按单节点查询即可。

用真实 PostgreSQL、独立连接池、房间宿主和 SSE 复核超出旧窗口的配对、跨宿主接手、入队与取消的延迟。队列达到 4,096 张票时，额外入队被拒绝，排在末尾的两张相容票仍可成组。阻塞一个玩法的实际分房请求时，另一玩法仍可入队、成组、取消。带 1,100 张互不匹配旧票的本机用例连续三轮测得入队 p95 为 7–8 毫秒、取消 p95 为 29–30 毫秒。从启动调度到经 SSE 观察到八组配对结果的 p95 为 1.46–1.50 秒。每轮包含 40 次入队、24 次取消和 16 个匹配结果。用例可通过以下命令重跑。

```powershell
python -B server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 -- github.com/kiroeko/astra-wanderer/server/platform/backend -run '^TestPostgresMatchHotQueue' -v
```
