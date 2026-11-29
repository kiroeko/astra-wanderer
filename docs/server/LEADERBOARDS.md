# 通用分数榜

玩家可通过 `POST /v1/scoreboards/{board}/lookup` 按 `participant_ids` 批量查独立榜，默认读取当前窗口，指定 `window` 可查历史窗口。`POST /v1/leaderboards/{mode}/lookup` 按 `character_ids` 批量查模式胜场，`season` 选择赛季，省略时查累计。两条入口每批接收 1 至 64 个 ID，`entries` 按榜单顺序返回绝对名次。重复 ID 合并，缺失或未公开的记录省略。C# 提供 `LookupScoreboardAsync` 和 `LookupLeaderboardAsync`。[双宿主回归](../../server/platform/backend/leaderboards_generic_postgres_test.go)

通用层提供独立的 `Scoreboard`。竞速、积分和小游戏可创建自己的榜，按规则提交主分和次分。模式胜场榜和赛季榜仍可通过原有入口查询。分数榜的定义和成绩由 PostgreSQL 持久化。[通用榜实现](../../server/platform/services/competition/scoreboards/mutations.go) · [胜场榜实现](../../server/platform/backend/leaderboards.go) · [赛季服务](../../server/platform/services/competition/seasons/seasons.go)

## 独立装配

一个程序可以只运行通用分数榜。`services/competition/scoreboards` 提供 PostgreSQL 存取，`application/scoreboards` 提供查询和运营用例，`httpapi/scoreboards` 提供可直接挂在 `http.ServeMux` 上的玩家和运营入口。Astra 主服使用相同的入口，并接入主服鉴权、发布校验与操作钩子。[主服接线](../../server/platform/backend/http_scoreboards.go) · [独立挂载回归](../../server/platform/backend/scoreboard_standalone_postgres_test.go)

```go
mux := http.NewServeMux()
repo := scoreboards.New(db)
queries := scoreboardapp.NewQueries(repo)
scoreboardhttp.RegisterScoreboardRoutes(mux, scoreboardhttp.RequirePlayer(authenticatePlayer), queries)

// Add this registration if the process also serves operator requests.
moderation := scoreboardapp.NewModeration(db)
scoreboardhttp.RegisterOperatorScoreboardRoutes(mux, scoreboardhttp.RequireOperator(authorizeOperator), moderation)
```

`authenticatePlayer` 检查玩家凭据，返回 `error`。`authorizeOperator` 接收请求与所需权限，返回 `identity.Identity` 和 `error`。运营写入在 PostgreSQL 事务内复核权限并记录回执、审计。启动前安装账号、榜单及所选的运营组件，Astra 的完整迁移使用同一份组件定义。[模块装配与空库验收](MODULES.md)

独立榜单按 `participant_id` 存取成绩。账号榜由程序在同一事务调用 `RegisterAccountParticipantTx` 登记真实账号，参赛者 ID 使用账号 ID，显示名读取账号当前值。Astra 在创建或更新角色时同步角色参赛者，现有角色 ID 仍可用于计分。账号或角色删除时清除该参赛者的成绩和个人回执内容，已用记分请求键继续保留。[参赛者登记](../../server/platform/services/competition/scoreboards/participants.go) · [榜单建表定义](../../server/platform/services/competition/scoreboards/schema_v1.sql)

## 创建、提交与删除

受信 Go 调用方通过平台装配的 `store.Scoreboards.Create` 登记榜的 `Key`、`Name`、`Order` 与 `Rule`。默认降序并保留最好成绩。相同键和定义重复登记时返回当前榜的 `ID`，更改已有定义会返回冲突。公开查询用 `Key`，提交和删除用实例 `ID`。同名榜删掉再建会获得新 `ID`，此前的提交和游标对新实例无效。 独立服务可用 `scoreboards.New(db)` 接入相同的 PostgreSQL 库。

受信 Go 可用 `store.Scoreboards.LookupDefinitions(ctx, ids)` 一次读取最多 64 个独立榜的定义，使用实例 ID。结果按首次请求顺序去重，省略缺失记录。同键重建后用新 ID 查询。[双宿主回归](../../server/platform/backend/definition_lookup_postgres_test.go)

| 规则 | 含义 |
| --- | --- |
| `replace` | 把本次主分和次分替换到记录。 |
| `best` | 先比较主分，再比较次分，并将优胜的整组成绩入榜。两项均来自同一次尝试。 |
| `increment` | 在两个分数上分别累加非负量。首次从零开始。 |
| `decrement` | 分别扣减两个非负量。首次从零开始，允许产生负分。 |

主分和次分均为 `-(2^53-1)` 到 `2^53-1` 的整数，超出范围的累加与扣减会产生冲突并回滚。榜按同一升序或降序对主分与次分排序，两项相同时按参赛者 ID 升序。每条记录因此都有稳定的唯一名次。[Nakama 分数规则](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_leaderboard.go#L415) · [Colyseus 保留最好成绩与附近排行](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/database/src/services/LeaderboardsService.ts#L56)

永久榜提交使用 `store.Scoreboards.Submit(ctx, boardID, participantID, requestKey, score, secondary)`。删除单条记录用 `store.Scoreboards.DeleteEntry(ctx, boardID, participantID, requestKey)`，删除整个榜用 `store.Scoreboards.Delete(ctx, boardID)`。同一榜实例的请求键跨提交、删除和周期共用。相同键和内容返回原始收据，内容变化返回冲突。删除重试保留此后重获的成绩。成绩与收据同时提交并随榜删除。

需要同时记分与发奖时，受信协调方打开一个 PostgreSQL 事务。先通过 `scoreboards.LockSubmissionBoardTx` 锁住榜单，再按对应领域顺序取得资产所需的账号或角色锁。随后 `scoreboards.SubmitInWindowTx` 锁定参赛者并写入成绩和请求回执。资产变更和组合回执同事务提交，任一步报错都回滚。普通玩家通过 HTTP 查询榜单，成绩由受信服务端写入。[组合事务回归](../../server/platform/backend/scoreboard_standalone_postgres_test.go)

## UTC 周期和提交次数

| 重置方式 | 榜定义 |
| --- | --- |
| 永久 | `ResetSeconds` 为零且 `ResetCron` 为空，窗号为 `0`。 |
| 固定间隔 | `ResetSeconds` 为正数。`ResetOffsetSeconds` 指定相对 Unix 纪元的对齐偏移，必须小于间隔。每天 UTC 06:00 重置使用 `86400` 秒间隔与 `21600` 秒偏移。 |
| 日历周期 | 填写 `ResetCron`。`ResetSeconds` 和 `ResetOffsetSeconds` 保持为零。普通表达式按分钟、小时、月日、月份、星期排列。 |

日历示例包括每月一日 UTC 07:15 的 `15 7 1 * *`，每年元旦 UTC 零点的 `@yearly`，每个工作日 UTC 22:00 的 `0 22 * * MON-FRI`。也可用 `@monthly`、`@weekly`、`@daily` 和 `@hourly`。表达式按分钟精度和 UTC 时区求值，建榜时检验语法及是否可求得下一次重置。返回的 `reset_cron` 展开常用别名、统一字段间空格，将字母大写。语法与求值由固定版本的 `gronx` 提供。[gronx 源码](https://github.com/adhocore/gronx/tree/v1.20.11) · [Nakama 重置表达式规则](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/internal/cronexpr/README.md)

周期榜第一个窗从建榜时刻开始，窗号为 `1`。固定间隔窗号连续递增，日历窗号根据 UTC 边界生成并保持稳定。调用方直接使用返回的窗号和分页游标。服务端按对应的 UTC 边界计算历史窗，停机期间经过的周期也能作为空窗查询。

玩法通过 `store.Scoreboards.CurrentWindow(ctx, boardID)` 取得本次尝试的窗号，提交时用 `store.Scoreboards.SubmitInWindow` 带回该窗号。授权删除用 `store.Scoreboards.DeleteEntryInWindow`。服务器在锁定参赛者之后按 PostgreSQL UTC 时间确认目标窗仍在开放。已成功的旧请求返回原收据，新请求指向已关闭的窗会返回 `scoreboards.ErrWindowChanged`。成绩、次数和收据按同一事务写入。

`MaxSubmissions` 为零时不限次数，正数限制参赛者在每个窗内能提交的次数。所有有效提交均计次，包括未刷新最好成绩的尝试。无效提交和同键重试不计次。删除只隐藏成绩，保留本窗已用次数。达到配额时返回 `scoreboards.ErrQuotaExceeded`。进入新窗后，成绩与次数从零开始统计，关闭窗保留历史成绩。[周期计算](../../server/platform/services/competition/scoreboards/windows.go) · [Nakama 生命周期参考](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/leaderboard_scheduler.go#L247)

## 周期结算回调

通过 `store.Scoreboards.RegisterResetListener(ctx, board.ID, listenerKey)` 订阅固定间隔或日历榜。首次登记从当前窗关闭时开始，重复登记继续使用已持久化的进度。同一个榜可有多个用途各异的监听器。跨宿主复用同名监听器时，结算规则应一致。删榜会清除其待办，重建后使用新实例 ID 重新登记。

```go
const listenerKey = "season-awards"
if err := store.Scoreboards.RegisterResetListener(ctx, board.ID, listenerKey); err != nil {
    return err
}
resets, err := scoreboards.NewResetDispatcher(store.Scoreboards, map[string]scoreboards.ResetHandler{
    listenerKey: func(ctx context.Context, tx *sql.Tx, reset scoreboards.Reset) error {
        leaders, err := reset.TopEntries(ctx, tx, 20)
        if err != nil {
            return err
        }
        return writeAwards(ctx, tx, reset.Board.ID, reset.ClosedWindow.ID, leaders)
    },
})
if err != nil {
    return err
}
options.ScoreboardResets = resets
```

`writeAwards` 由业务层实现。传入 `backend.APIOptions` 后，通用宿主通过独立工作循环执行回调。自建宿主可调用 `resets.Run(ctx, logger)`，也可手动调用 `resets.Dispatch(ctx, limit)`。回调收到榜定义、已关闭的窗及其下一窗。回补时下一窗也可能已经关闭。即使没有玩家上榜，已登记的关闭窗也会触发回调。

回调开始前，PostgreSQL 榜行锁保证截止前获准的写入已经提交或回滚。`TopEntries` 在回调事务中读取最终名次。结算写入和监听器进度在同一事务提交。多个宿主可以同时轮询，每个榜实例、监听器、窗最多产生一次已提交的结算。回调应使用传入的 `ctx` 和 `tx` 完成短事务；在结算期间，对同一个榜的写入需要等待。由分发器负责提交和回滚。发放奖励或写通知使用同一事务中的 SQL 变更。需要邮件或外部推送时，在同一事务写入待发送记录，由独立投递器处理。

回调失败时本次事务回滚，正常运行的宿主按 5 秒间隔重试。宿主中断时，其他宿主从 PostgreSQL 的待办进度接手，按每个监听器的窗口顺序回补。后台工作循环每批最多尝试 32 个回调，预算 2 秒，每个回调事务最多分配 1 秒。单次 `Dispatch` 可指定最多 100 个尝试。一次调用失败可能导致重跑回调代码，结算和检查点的原子提交保证同一次结算只落库一次。[回调实现](../../server/platform/services/competition/scoreboards/resets.go) · [Nakama 重置回调](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/leaderboard_scheduler.go#L321)

## 玩家查询

以下路由要求游戏账号会话。`after` 在目录中是上页的 `next_key`，在成绩查询中是 `next_cursor`。成绩查询默认当前窗，续页使用游标携带的窗号，跨越重置时仍可继续读历史。指定了 `window` 的续页必须与游标窗号一致。跨页间发生的成绩变动会影响下一页。单页中的名次与成绩来自同一个数据库快照。

| HTTP | 结果 | C# SDK |
| --- | --- | --- |
| `GET /v1/scoreboards?after=&limit=32` | 按键分页的榜目录。 | `ScoreboardsAsync` |
| `GET /v1/scoreboards/{key}?after=&limit=20` | 榜定义、升降序成绩和下一页游标。 | `ScoreboardAsync` |
| `GET /v1/scoreboards/{key}?window=1&after=&limit=20` | 指定窗的成绩，包括关闭窗。 | `ScoreboardWindowAsync` |
| `GET /v1/scoreboards/{key}?from_rank=25&limit=20` | 从绝对第 25 名开始取成绩。可用 `window` 指定历史窗。续页沿用 `next_cursor`。 | `ScoreboardFromRankAsync` |
| `GET /v1/scoreboards/{key}/around/{participant}?limit=11` | 当前窗中该参赛者附近的名次。靠近首尾时从另一侧补齐。 | `ScoreboardAroundAsync` |
| `GET /v1/scoreboards/{key}/around/{participant}?window=1&limit=11` | 指定窗中该参赛者附近的名次。 | `ScoreboardAroundInWindowAsync` |
| `GET /v1/scoreboards/{key}/windows?before=0&limit=20` | 当前窗与最近关闭窗。续页将 `next_before` 传回。 | `ScoreboardWindowsAsync` |

分数查询使用有序索引取有限条目，需要绝对名次的页面以第一条记录为锚点统计其前方记录数。跨宿主直接读取 PostgreSQL 的同一份成绩。[排序与分页](../../server/platform/services/competition/scoreboards/entries.go) · [客户端入口](../../client/network/Astra.Network/BackendClient.Scoreboards.cs)

按名次跳转接受 `from_rank=1..10000`，与非空的 `after` 互斥。首条成绩包含指定名次。查询在同一数据库快照内用榜的排序索引查到前一名，再按主分、次分和角色 ID 续读。隐藏或已删除的记录不计入名次。有成绩时，最后一名之后紧邻的名次返回空页。找不到前一名时返回 404。空榜的第 1 名仍可正常返回空页。

可信 Go 调用方可用 `store.Scoreboards.CursorFromRank(ctx, key, window, rank)` 只取游标，`window=nil` 选择当前窗，指定窗号可读历史。游标固定榜实例、排序方向与窗号，包括第 1 名；到另一宿主或跨窗重置后仍可用。定位按请求时可见的排序键确定，前一条成绩此后被删除时，续页仍按保存的键读取并返回当时的名次。HTTP 限制跳转深度以控制有序索引读取量，可信调用方可按执行预算选择更深的名次。[真实 PostgreSQL 回归](../../server/platform/backend/leaderboards_rank_cursor_postgres_test.go) · [C# 历史窗口验收](../../client/network/Astra.Network.Tests/ScoreboardWindowChecks.cs)

## 运营管理

「榜单」页面可创建独立榜，查看排序、计分规则、限制、周期和指定角色的名次。读取使用 `rankings.read`，建榜和修正使用 `rankings.write`，删除使用 `rankings.delete`。所有写操作都要求填写 `reason`（去掉首尾空白后最多 160 个字符）并发送 `Idempotency-Key`（最多 96 个字母、数字、点、下划线或连字符）。相同管理员、请求键和内容的成功请求可在其他宿主重试。更改请求内容返回 409。操作、收据及审计在同一个 PostgreSQL 事务中提交。

| HTTP | 用途 |
| --- | --- |
| `GET /v1/admin/scoreboards?after=&limit=32` | 按榜键分页，续页使用 `next_key`。 |
| `POST /v1/admin/scoreboards` | 提交榜定义和 `reason`，成功返回独立榜实例。 |
| `GET /v1/admin/scoreboards/{key}?window=&participant_id=&after=&limit=20` | 默认读当前窗。可指定周期，或用 `participant_id` 精确查一名参赛者。指定参赛者时省略 `after`。运营成绩额外返回字符串 `revision`。 |
| `GET /v1/admin/scoreboards/{key}/windows?before=&limit=20` | 当前窗与历史窗。续页使用 `next_before`。 |
| `PUT /v1/admin/scoreboards/{id}/entries/{participant}` | 提交 `window_id`、`revision`、`score`、`secondary_score`、`reason`。更正关闭窗的公开成绩时同时提交 `historical: true`。 |
| `DELETE /v1/admin/scoreboards/{id}/entries/{participant}` | 提交 `window_id`、`revision`、`reason`。隐藏关闭窗的公开成绩时同时提交 `historical: true`。 |
| `DELETE /v1/admin/scoreboards/{id}` | 提交 `reason`，按实例删除整个榜，级联清除成绩、玩法提交收据和该实例待处理的周期回调。运营审计和删除收据保留。 |

当前窗的修正和单条删除保留已用提交次数。玩法提交和运营修改都会更新记录修订。遇到修订或窗口冲突时，重新读取选定的窗口再提交。当前窗的单条删除后，参赛者在还有提交机会时可以用合法的新成绩重新上榜。重新创建同名榜会产生新实例 ID，重试原实例的删除只返回原收据。[运营实现](../../server/platform/backend/operator_scoreboards.go)

关闭窗的查询、分页和附近名次按更正后的公开成绩排序。隐藏的成绩从这些查询移除。历史写入留有独立审计，修订取自该窗口最新的运营响应。原成绩和提交次数保留，延迟重跑的 `ScoreboardReset.TopEntries` 仍按结算时的原始排名读取。[重置回归](../../server/platform/backend/leaderboards_resets_postgres_test.go) · [双宿主运营验收](../../server/scripts/postgres_operator_rankings.py)

### 模式胜场

运营台「榜单」的「模式胜场」可查看已配置排位模式的累计与赛季结果，可翻查历史赛季或精确查找角色。两个接口都使用 `rankings.read`。成绩来自玩家胜场榜的同一份数据，同分按角色 ID 排序。

| HTTP | 用途 |
| --- | --- |
| `GET /v1/admin/rankings/modes/{mode}/seasons?after=&limit=20` | 赛季从新到旧分页，使用 `next_cursor` 续页。 |
| `GET /v1/admin/rankings/modes/{mode}/wins?season=&character_id=&after=&limit=20` | 省略 `season` 查累计。指定角色时省略 `after`。角色在该范围没有成绩时返回空列表。 |

胜场 `wins` 为十进制字符串，保留完整整数精度。胜场游标绑定模式及赛季，同一筛选可切换宿主继续查询。[双宿主回归](../../server/platform/backend/operator_mode_wins_postgres_test.go)

Nakama 的秒、年份表达式扩展及独立于排行榜的赛事参与次数仍需后续覆盖。
