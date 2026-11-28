# 单次赛事与周期赛事

赛事在有排位成绩的模式上运行。玩家按角色报名，服务端按权威房间结果的发生时间给当时已报名的角色记胜场。胜场降序排列，同分按角色 ID 升序。至少一胜的第一名领取配置的冠军奖励。赛程结束五秒后开始尝试结算，仍有相关排位结果在持久队列时继续等待。冠军、金币、物品、资产流水与通知在同一事务写入，跨宿主重跑也只发放一次。 [赛事实现](../../server/platform/backend/tournaments.go)

## 配置周期

周期定义保留同一个 `key`。每次开放都会生成独立的赛事 `id`，并通过 `series_id` 关联周期定义。报名、胜场、排行和奖励都属于赛事实例。新的实例需要重新报名，旧实例按原有接口查询。

| 字段 | 含义 |
| --- | --- |
| `key`、`mode`、`name` | 周期的稳定名称键、排位模式与展示名。相同键和相同定义重复提交返回原记录。更改既有定义返回冲突。 |
| `starts_at`、`ends_at` | 首场从 `starts_at` 开放。可省略 `ends_at` 以持续举办，填写时作为整项赛事的截止时间。 |
| `duration_seconds` | 每一期的开放时长。期末为开放时长、下一次重置时间和整项截止时间三者中的最早时刻。 |
| `reset_seconds`、`reset_offset_seconds` | 固定周期及以 Unix 纪元为基准的秒偏移，偏移必须小于周期。 |
| `reset_cron` | 五字段 UTC 日历计划或 `@monthly` 等别名。填写后固定周期字段保持为零。 |
| `reward_gold`、`reward_item` | 每期冠军奖励。`reward_item` 由 `key` 和 `quantity` 组成。 |

比如每个月第一天 UTC 12:00 开一场持续两小时的比赛，可以把首场设为 `2026-12-01T12:00:00Z`，使用 `reset_cron` 为 `0 12 1 * *`、`duration_seconds` 为 `7200`。两次开放之间允许有休赛间隔。玩家只在实例的 `[starts_at, ends_at)` 内报名。单次赛事保留原有报名和结算入口。

## 宿主恢复

赛事定义、实例与补跑进度保存在 MySQL，维护循环按数据库 UTC 时间运行。同一期开始时间在该周期中唯一。多个宿主可同时执行维护，数据库确保只发布一份同期实例。宿主恢复时优先发布当前与下一期，再按时间顺序补齐遗漏的历史。每轮最多处理十六项周期，每项最多推进八个历史起点。停机期间无人报名的实例仍会在历史中可查，并按空榜正常关闭。 [周期实现](../../server/platform/backend/tournaments_series.go) · [Nakama 周期和开放时长参考](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_tournament.go#L714)

## HTTP 和客户端

| 入口 | 用途 | C# SDK |
| --- | --- | --- |
| `GET /v1/tournaments` | 最近的单次与周期赛事实例。 | `TournamentsAsync` |
| `GET /v1/tournaments/series?after=&limit=50` | 周期定义按键升序。下一页可以用本页末尾的 `key`。 | `TournamentSeriesAsync` |
| `GET /v1/tournaments/series/{key}/instances?before=&limit=50` | 按开始时间倒序查询实例。续页使用返回的 RFC 3339 `next_before`。 | `TournamentInstancesAsync` |
| `POST /v1/tournaments/{id}/entries` | 对具体实例报名，输入 `character_id`。 | `EnterTournamentAsync` |
| `GET /v1/tournaments/{id}/leaderboard` | 查看具体实例的排行。 | `TournamentBoardAsync` |
| `GET /v1/admin/tournaments/series` | 运营周期目录，需 `tournaments.read`。 | |
| `POST /v1/admin/tournaments/series` | 运营创建周期，需 `tournaments.write`。 | |
| `GET /v1/admin/tournaments/series/{key}/instances` | 运营查周期历史，需 `tournaments.read`。 | |

赛事专用的开放或结束回调、参与容量和每人尝试次数仍待实现。通用分数榜的重置回调在 [排行榜文档](LEADERBOARDS.md) 说明。
