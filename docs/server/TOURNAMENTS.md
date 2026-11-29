# 单次赛事与周期赛事

赛事按角色报名。默认 `scoring: "wins"` 在排位模式中按权威房间结果记胜场，胜场降序排列，同分按角色 ID 升序。至少一胜的第一名获得冠军奖励。显式计分赛事使用玩法提交的主分和次分。赛程结束五秒后尝试结算。胜场赛事等待当期已登记的房间结果提交，房间战果的成绩、奖励和回执在同一事务落库。待结算实例每批有上限，领取后推迟该实例下次尝试，让其他已结束赛事继续结算。最终冠军和冠军奖待发任务在同一事务登记，奖励后台按该义务提交冠军资产、流水、通知和派彩回执。跨宿主重试只发放一次。[赛事实现](../../server/platform/backend/tournaments.go) · [结算故障回归](../../server/platform/backend/reward_settlement_postgres_test.go)

受信 Go 可用 `Store.LookupTournaments(ctx, ids)` 一次按实例 ID 读取最多 64 个赛事定义。结果按首次请求顺序去重，省略缺失记录，保留已经结束或取消的实例。[双宿主回归](../../server/platform/backend/definition_lookup_postgres_test.go)

## 配置周期

周期定义保留同一个 `key`。每次开放都会生成独立的赛事 `id`，并通过 `series_id` 关联周期定义。报名、成绩、排行和奖励都属于赛事实例。新的实例需要重新报名，旧实例按原有接口查询。

| 字段 | 含义 |
| --- | --- |
| `key`、`mode`、`name` | 周期的稳定名称键、玩法模式与展示名。相同键和相同定义重复提交返回原记录。更改既有定义返回冲突。 |
| `starts_at`、`ends_at` | 首场从 `starts_at` 开放。可省略 `ends_at` 以持续举办，填写时作为整项赛事的截止时间。 |
| `duration_seconds` | 每一期的开放时长。期末为开放时长、下一次重置时间和整项截止时间三者中的最早时刻。 |
| `reset_seconds`、`reset_offset_seconds` | 固定周期及以 Unix 纪元为基准的秒偏移，偏移必须小于周期。 |
| `reset_cron` | 五字段 UTC 日历计划或 `@monthly` 等别名。填写后固定周期字段保持为零。 |
| `reward_gold`、`reward_item` | 每期冠军奖励。`reward_item` 由 `key` 和 `quantity` 组成。 |
| `max_entrants`、`max_attempts` | 每期最多报名角色数和每个角色可用的计分尝试次数。两者分别用 `0` 表示不限，单次赛事也支持这两个字段。 |
| `scoring`、`sort_order`、`score_rule` | 计分类型、排序方向和计分规则。胜场规则为默认值，显式分数模式见下文。 |

比如每个月第一天 UTC 12:00 开一场持续两小时的比赛，可以把首场设为 `2026-12-01T12:00:00Z`，使用 `reset_cron` 为 `0 12 1 * *`、`duration_seconds` 为 `7200`。两次开放之间允许有休赛间隔。玩家只在实例的 `[starts_at, ends_at)` 内报名。单次赛事保留原有报名和结算入口。

## 宿主恢复

赛事定义、实例与补跑进度保存在 PostgreSQL，维护循环按数据库 UTC 时间运行。同一期开始时间在该周期中唯一。多个宿主可同时执行维护，数据库确保只发布一份同期实例。宿主恢复时优先发布当前与下一期，再按时间顺序补齐遗漏的历史。每轮最多处理十六项周期，每项最多推进八个历史起点。停机期间无人报名的实例仍会在历史中可查，并按空榜正常关闭。 [周期实现](../../server/platform/backend/tournaments_series.go) · [Nakama 周期和开放时长参考](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_tournament.go#L714)

## 报名容量与计分次数

报名按角色计算。实例带有当前的 `entrant_count`，达到容量时新的报名返回 `409 tournament_full`。已报名角色在开放期间可以重复提交原报名。周期切换后的新实例从空榜和初始限额开始。

每条独立的权威计分结果使用一次尝试。默认胜场赛事收到 `CountWin` 房间结果时，已报名角色的赛事胜场和尝试次数同时增加，重复投递由房间结果回执去重。赛事限额耗尽时仍发放该房间的常规奖励，并保留模式和赛季计分。延迟投递按结果发生时间查找原赛事实例、检查当时的报名资格，并在持久发奖事务中扣除原期名额。不同结果按落库顺序使用剩余名额。

玩法可通过受信 Go 入口 `Store.RecordTournamentAttempt(ctx, instanceID, characterID, requestID, won)` 提交包含失败在内的权威尝试。`won=false` 使用一次机会但胜场保持原值。由房间发奖上报的胜场已消耗对应机会，同一个结果请选择一次上报。玩家接口只负责报名和读取。计分次数用完时，Go 会返回 `ErrTournamentAttemptsExhausted`。

运营者可以在开放期给已报名且有次数上限的角色增加机会。请求填写 `character_id`、`request_id` 和正整数 `amount`。Go 玩法可用 `Store.GrantTournamentAttempts`。已成功的记录和补发会保留原收据，同一实例、角色和请求 ID 的重试返回原结果，改变请求内容返回冲突。收据可以跨结束时间重试，新增操作需要处于实例开放期内。已结算的房间结果按原收据处理，补发后由新结果使用新增名额。 [次数接口](../../server/platform/backend/tournaments_attempts.go) · [Nakama 报名和次数参考](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_tournament.go#L76)

## 主分和次分

单次赛事和周期定义都可设置 `scoring: "score"`。为该实例选择 `sort_order`（`ascending` 或 `descending`）及 `score_rule`（`best`、`replace`、`increment` 或 `decrement`）。默认高分优先、保留最佳成绩对。主分相同时比较次分，再按角色 ID 升序。同一个系列的各期继承固定规则，成绩和报名独立。主分和次分都支持 `−(2^53−1)` 至 `2^53−1` 的精确整数。累加和递减接收非负变动量，最终越界时整个提交失败。[共享计分规则](../../server/platform/services/competition/scoring/scoring.go)

已报名角色由受信玩法调用 `Store.SubmitTournamentScore(ctx, instanceID, characterID, requestID, scoring.Value{Score: 1200, Secondary: 30})`。结果返回该次操作后的主分、次分、尝试额度和 `applied`。已接受的较差成绩仍消耗一次尝试。`RecordTournamentAttempt(..., false)` 可记录没有成绩的失败。`Store.DeleteTournamentScore(ctx, instanceID, characterID, requestID)` 移除当前成绩，保留报名和已用次数。之后合法提交从新成绩开始。同一实例、角色和请求 ID 跨宿主返回原收据，更换动作、结果或数值时返回冲突。开放期结束或取消后可重试成功收据，新的提交或移除会被拒绝。所有操作使用 PostgreSQL 锁保护同一实例和角色记录。[Go 计分入口](../../server/platform/backend/tournaments_scoring.go)

未提交成绩和移除成绩的角色不占公开名次。零分和负分可以获胜，也可以被运营按当前权限更正。显式计分赛事结算时，使用原成绩对确定冠军；公示修正进入单独的历史字段。普通房间奖励和赛季胜场仍由原有流程发放。客户端从既有赛事名次与报名接口读取 `score` 和 `secondary_score`，无成绩时省略。[双宿主回归](../../server/platform/backend/tournaments_scoring_postgres_test.go)

参考 Nakama 的受信 `TournamentRecordWrite` 和 `TournamentRecordDelete`。Astra 每个实例采用固定计分规则，按已提交的主次分组合计算最佳名次；运营更正记录变更原因。[上游接口](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go_nakama.go#L3219)

## HTTP 和客户端

| 入口 | 用途 | C# SDK |
| --- | --- | --- |
| `GET /v1/tournaments?mode=&starts_before=&ends_after=&after=&limit=32` | 单次与周期赛事实例按开始时间和 ID 倒序。支持按玩法和时间范围交集筛选。 | `TournamentsAsync` |
| `GET /v1/tournaments/series?after=&limit=50` | 周期定义按键升序。下一页可以用本页末尾的 `key`。 | `TournamentSeriesAsync` |
| `GET /v1/tournaments/series/{key}/instances?before=&limit=50` | 按开始时间倒序查询实例。续页使用返回的 RFC 3339 `next_before`。 | `TournamentInstancesAsync` |
| `POST /v1/tournaments/{id}/entries` | 对具体实例报名，输入 `character_id`。 | `EnterTournamentAsync` |
| `GET /v1/tournaments/{id}/entries?character_id=...` | 查询本人角色的报名时间、胜场或主次分、已用次数 `attempts_used`、计入补发的上限 `max_attempts`、补发次数 `extra_attempts` 及资格状态 `disqualified`。 | `TournamentEntryAsync` |
| `GET /v1/tournaments/{id}/leaderboard?limit=100&cursor=` | 从榜首分页查看指定实例公开展示的排行、胜场或主次分及尝试次数。 | `TournamentBoardAsync` |
| `POST /v1/tournaments/{id}/leaderboard/lookup` | 用 `character_ids` 批量查询 1 至 64 个角色的公开成绩。 | `LookupTournamentRanksAsync` |
| `GET /v1/tournaments/{id}/leaderboard/around/{character}?limit=11&cursor=` | 以角色为锚点读取指定赛期的公开名次，可前后翻页。 | `TournamentBoardAroundAsync` |
| `POST /v1/admin/tournaments/{id}/attempts` | 增加一个参赛角色的尝试次数，需 `tournaments.write`。 | |
| `GET /v1/admin/tournaments` | 运营赛季实例目录，需 `tournaments.read`。返回 `tournaments` 和 `next_cursor`，可选模式、时间范围、精确 `id` 和名称片段 `name`。 | |
| `GET /v1/admin/tournaments/{id}` | 按实例 ID 读单场赛事的日程、规则和当前状态，需 `tournaments.read`。 | |
| `GET /v1/admin/tournaments/series` | 运营周期目录，需 `tournaments.read`。 | |
| `POST /v1/admin/tournaments/series` | 运营创建周期，需 `tournaments.write`。 | |
| `GET /v1/admin/tournaments/series/{key}/instances` | 运营查周期历史，需 `tournaments.read`。 | |

目录返回 `tournaments` 和 `next_cursor`。续页传入 `after`，保留玩法和日期条件。日期采用 RFC 3339，开始时间必须早于 `starts_before`，结束时间必须晚于 `ends_after`。两类榜单返回 `ranks`，每页可设 1 至 100 名。榜首页通过 `next_cursor` 续读。角色附近的页可以向两个方向阅读，首读以指定角色为中心，靠近榜首或榜尾时尽量填满。成绩同分时按角色 ID 排序。所有榜单游标绑定赛期与入口，附近游标还绑定锚点。边界成绩被更正或隐藏时需重新读取。批查保留绝对名次，省略未公开成绩，重复 ID 合并。[跨宿主回归](../../server/platform/backend/tournaments_around_postgres_test.go)

## 提前取消

从运营台「活动赛事」选择一场未结算的赛事，可在开赛前、比赛期间或到期等待结算时取消。HTTP 使用 `POST /v1/admin/tournaments/{id}/cancel`，要求 `tournaments.write`、`Idempotency-Key` 及 `{"reason":"取消原因"}`。成功返回 `id` 和 PostgreSQL 记录的 `canceled_at`，操作与审计和回执同事务提交。同一操作者以相同请求键及内容重试会取回原回执。新请求取消已取消实例返回 `409 tournament_canceled`，已结算实例返回 `409 tournament_settled`。可信调用方可用 `Store.CancelTournament(ctx, id, reason)`，重复调用取回原取消记录。

取消按赛事实例生效。原计划时间、报名、分数、已用次数和审计保留，目录和 SDK 的 `canceled_at` 表示该实例已取消。历史榜继续可查。周期赛事从下一个计划实例继续举办，补跑时仍使用原取消实例。取消的实例停止新报名、当期计分、尝试次数补发和运营名次修改。已成功的收据仍可重试。尚未入库的房间结果可继续发放常规对局奖励和记入模式或赛季胜场。

取消与冠军结算由同一实例行锁裁决。先提交取消时，之后不发冠军奖励。先完成结算时，冠军、资产与通知由已提交的结算保留。未完成的开放或结束回调不再调度。正在运行的回调在提交前检查实例状态，若取消先提交，回调事务整体回滚。已提交的回调和其效果保留。回调中需要发送外部消息时，应沿用事务内写入待发送记录的规则。[跨宿主回归](../../server/platform/backend/tournaments_cancel_postgres_test.go)

## 运营排行管理

从运营台「榜单 → 赛事榜」选择单次或周期实例。`GET /v1/admin/rankings/tournaments?after=&limit=32` 按开始时间和实例 ID 倒序，续页用 `next_cursor`。`GET /v1/admin/tournaments/{id}/rankings?character_id=&after=&limit=50` 查看公开成绩、已用次数、补发次数和资格状态。公开成绩排在前面，尚无成绩、取消资格和历史隐藏的记录仍可查询，`ranked: false` 表示当前没有公开名次。指定角色时省略 `after`。两个入口都使用 `rankings.read`。

响应中的 `editable` 来自 PostgreSQL 时钟和结算状态，赛程开放期间为真。修正成绩用 `PUT /v1/admin/tournaments/{id}/rankings/{character}`，需 `rankings.write`，请求填写 `revision` 和 `reason`。胜场赛事填写上限为已用尝试次数的 `wins`，显式计分赛事填写 `score` 和 `secondary_score`。`wins` 和 `revision` 使用十进制字符串。取消资格使用同一路径的 `DELETE`，提交 `revision` 和 `reason`，需要 `rankings.delete`。两种操作共用[榜单请求键和审计规则](LEADERBOARDS.md#运营管理)，并校验最新修订与赛事开放时间。

取消资格保留原成绩、占用的报名名额和已消耗次数。该角色从赛事排名移除，失去赛事冠军资格。开放期内再次报名、新赛事计分和补发尝试次数返回 `409 tournament_entry_disqualified`。已成功操作的原收据可重试，普通对局奖励和赛季榜仍按原规则结算。[运营实现](../../server/platform/backend/operator_tournament_rank.go)

结算完成后，运营查询返回 `historical_editable: true`。在同一条 `PUT` 或 `DELETE` 请求中加 `historical: true`，可更正或隐藏该实例的公开成绩。历史隐藏通过 `historical_hidden` 标识，原有的参赛资格通过 `disqualified` 显示。结算冠军、奖励流水、原成绩、尝试次数和延迟回调读取的最终排名均保留。历史操作分别记录审计，修改需使用最新修订和原实例 ID。[赛后回归](../../server/platform/backend/operator_tournament_rank_postgres_test.go)

## 开放和结束回调

结束回调观察已提交的最终名次与冠军。冠军奖发放由奖励队列独立执行，可按赛事 ID 在运营投递列表查看。 [奖励投递诊断](BACKEND.md#奖励投递诊断)

业务层可通过 `Store.RegisterTournamentLifecycleListener(ctx, listenerKey)` 登记受信 Go 回调。监听器覆盖单次和周期赛事，从首次登记时刻开始接收边界。多个用途可以使用不同的监听键。同一监听键在所有参与宿主上应对应相同的处理逻辑。重复登记保留初次生效时间和已完成的投递。

```go
const listenerKey = "tournament-analytics"
if err := store.RegisterTournamentLifecycleListener(ctx, listenerKey); err != nil {
    return err
}
lifecycle, err := backend.NewTournamentLifecycleDispatcher(store, map[string]backend.TournamentLifecycleHandler{
    listenerKey: recordTournamentLifecycle,
})
if err != nil {
    return err
}
options.TournamentLifecycle = lifecycle
```

`recordTournamentLifecycle` 接收 `ctx`、PostgreSQL `tx` 和 `TournamentLifecycleEvent`。`TournamentOpened` 的 `Boundary` 是计划开始时刻，`TournamentEnded` 的 `Boundary` 是计划结束时刻。回调一并取得实例 ID、奖励和限制等赛程参数。周期赛事会附带定义和仍在计划内的下一场开始时刻。结束事件在权威结果、冠军和奖励完成结算后可投递，并附带 `Final`。在回调事务中可用 `event.TopEntries(ctx, tx, limit)` 查询最终排名。

同一监听器的同一期赛事先投递开放，再投递结束。若监听登记发生在开放以后，该期只投递结束事件。结算时会补建停机期间遗漏的开放事件。`OperationID` 根据实例、监听键和阶段稳定生成。回调效果与投递确认使用同一个 PostgreSQL 事务提交，主机中断后可以由其他宿主接手，未提交的回调代码可能重跑。需要发送外部消息时，请在回调事务内写入待投递记录，再由独立发送器处理。

通用宿主在独立循环执行回调。自建宿主可运行 `lifecycle.Run(ctx, logger)` 或按需调用 `lifecycle.Dispatch(ctx, limit)`。默认每秒唤醒，单批预算 2 秒且最多 32 项，单次回调事务预算 1 秒。失败的投递在 5 秒后重试。开放回调使用独立的投递锁，赛事报名、房间模拟和冠军结算各自推进。 [赛事生命周期实现](../../server/platform/backend/tournaments_lifecycle.go) · [Nakama 赛事结束与重置通知参考](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/leaderboard_scheduler.go#L287)

通用分数榜的重置回调见 [排行榜文档](LEADERBOARDS.md)。
