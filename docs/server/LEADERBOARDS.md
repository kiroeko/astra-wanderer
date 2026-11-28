# 通用分数榜

通用层提供独立的 `Scoreboard`。竞速、积分和小游戏可创建自己的榜，按规则提交主分和次分。模式胜场榜和赛季榜仍可通过原有入口查询。分数榜的定义和成绩由 MySQL 持久化。[通用榜实现](../../server/platform/backend/leaderboards_generic.go) · [胜场榜实现](../../server/platform/backend/leaderboards.go)

## 创建、提交与删除

受信 Go 调用方使用 `Store.CreateScoreboard` 登记榜的 `Key`、`Name`、`Order` 与 `Rule`。默认降序并保留最好成绩。相同键和定义重复登记时返回当前榜的 `ID`，更改已有定义会返回冲突。公开查询用 `Key`，提交和删除用实例 `ID`。同名榜删掉再建会获得新 `ID`，此前的提交和游标对新实例无效。

| 规则 | 含义 |
| --- | --- |
| `replace` | 把本次主分和次分替换到记录。 |
| `best` | 先比较主分，再比较次分，并将优胜的整组成绩入榜。两项均来自同一次尝试。 |
| `increment` | 在两个分数上分别累加非负量。首次从零开始。 |
| `decrement` | 分别扣减两个非负量。首次从零开始，允许产生负分。 |

主分和次分均为 `-(2^53-1)` 到 `2^53-1` 的整数，超出范围的累加与扣减会产生冲突并回滚。榜按同一升序或降序对主分与次分排序，两项相同时按角色 ID 升序。每条记录因此都有稳定的唯一名次。[Nakama 分数规则](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_leaderboard.go#L415) · [Colyseus 保留最好成绩与附近排行](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/database/src/services/LeaderboardsService.ts#L56)

永久榜提交使用 `Store.SubmitScore(ctx, boardID, characterID, requestKey, score, secondary)`。删除单条记录用 `Store.DeleteScore(ctx, boardID, characterID, requestKey)`，删除整个榜用 `Store.DeleteScoreboard(ctx, boardID)`。同一榜实例的请求键跨提交、删除和周期共用。相同键和内容返回原始收据，内容变化返回冲突。删除重试保留此后重获的成绩。成绩与收据同时提交并随榜删除。

## UTC 周期和提交次数

`ResetSeconds` 为零时使用永久窗 `0`。正数指定固定间隔，`ResetOffsetSeconds` 指定相对 Unix 纪元的对齐偏移，必须小于间隔。比如每天 UTC 06:00 重置使用 `86400` 秒间隔与 `21600` 秒偏移，每周一 UTC 零点使用 `604800` 秒间隔与 `345600` 秒偏移。周期榜第一个窗从建榜时刻开始，后续按 UTC 边界切换，窗号由 `1` 连续递增。服务停止期间经过的周期也能作为空窗查询。

玩法通过 `Store.CurrentScoreboardWindow(ctx, boardID)` 取得本次尝试的窗号，提交时用 `Store.SubmitScoreInWindow` 带回该窗号。授权删除用 `Store.DeleteScoreInWindow`。服务器在锁定角色之后按 MySQL UTC 时间确认目标窗仍在开放。已成功的旧请求返回原收据，新请求指向已关闭的窗会返回 `ErrScoreWindowChanged`。成绩、次数和收据按同一事务写入。

`MaxSubmissions` 为零时不限次数，正数限制角色在每个窗内能提交的次数。所有有效提交均计次，包括未刷新最好成绩的尝试。无效提交和同键重试不计次。删除只隐藏成绩，保留本窗已用次数。达到配额时返回 `ErrScoreQuotaExceeded`。进入新窗后，成绩与次数从零开始统计，关闭窗保留历史成绩。[周期计算](../../server/platform/backend/leaderboards_windows.go) · [Nakama 生命周期参考](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/leaderboard_scheduler.go#L247)

## 玩家查询

以下路由要求游戏账号会话。`after` 在目录中是上页的 `next_key`，在成绩查询中是 `next_cursor`。成绩查询默认当前窗，续页使用游标携带的窗号，跨越重置时仍可继续读历史。指定了 `window` 的续页必须与游标窗号一致。跨页间发生的成绩变动会影响下一页。单页中的名次与成绩来自同一个数据库快照。

| HTTP | 结果 | C# SDK |
| --- | --- | --- |
| `GET /v1/scoreboards?after=&limit=32` | 按键分页的榜目录。 | `ScoreboardsAsync` |
| `GET /v1/scoreboards/{key}?after=&limit=20` | 榜定义、升降序成绩和下一页游标。 | `ScoreboardAsync` |
| `GET /v1/scoreboards/{key}?window=1&after=&limit=20` | 指定窗的成绩，包括关闭窗。 | `ScoreboardWindowAsync` |
| `GET /v1/scoreboards/{key}/around/{character}?limit=11` | 当前窗中该角色附近的名次。靠近首尾时从另一侧补齐。 | `ScoreboardAroundAsync` |
| `GET /v1/scoreboards/{key}/around/{character}?window=1&limit=11` | 指定窗中该角色附近的名次。 | `ScoreboardAroundInWindowAsync` |
| `GET /v1/scoreboards/{key}/windows?before=0&limit=20` | 当前窗与最近关闭窗。续页将 `next_before` 传回。 | `ScoreboardWindowsAsync` |

分数查询使用有序索引取有限条目，需要绝对名次的页面以第一条记录为锚点统计其前方记录数。跨宿主直接读取 MySQL 的同一份成绩。[排序与分页](../../server/platform/backend/leaderboards_scores.go) · [客户端入口](../../client/network/Astra.Network/BackendClient.Scoreboards.cs)

按月等可变长度的日历周期、通用重置回调和独立于排行榜的赛事参与次数仍需后续覆盖。
