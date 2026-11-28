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

提交使用 `Store.SubmitScore(ctx, boardID, characterID, requestKey, score, secondary)`。删除单条记录用 `Store.DeleteScore(ctx, boardID, characterID, requestKey)`，删除整个榜用 `Store.DeleteScoreboard(ctx, boardID)`。同一榜实例的请求键跨提交与删除共用。相同键和内容返回原始收据，内容变化返回冲突。删除重试也不会清掉此后重获的成绩。成绩与收据同时提交并随榜删除。

## 玩家查询

以下路由要求游戏账号会话。`after` 在目录中是上页的 `next_key`，在成绩查询中是 `next_cursor`。跨页间发生的成绩变动会影响下一页。单页中的名次与成绩来自同一个数据库快照。

| HTTP | 结果 | C# SDK |
| --- | --- | --- |
| `GET /v1/scoreboards?after=&limit=32` | 按键分页的榜目录。 | `ScoreboardsAsync` |
| `GET /v1/scoreboards/{key}?after=&limit=20` | 榜定义、升降序成绩和下一页游标。 | `ScoreboardAsync` |
| `GET /v1/scoreboards/{key}/around/{character}?limit=11` | 包含该角色的名次窗口。靠近首尾时从另一侧补齐。 | `ScoreboardAroundAsync` |

分数查询使用有序索引取有限条目，需要绝对名次的页面以第一条记录为锚点统计其前方记录数。跨宿主直接读取 MySQL 的同一份成绩。[排序与分页](../../server/platform/backend/leaderboards_scores.go) · [客户端入口](../../client/network/Astra.Network/BackendClient.Scoreboards.cs)

本轮覆盖独立榜实例、提交规则、分页、附近名次及删除。周期重置与可配置提分次数是后续能力。
