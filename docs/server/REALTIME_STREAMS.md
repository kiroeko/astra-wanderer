# 通用实时流

游戏模块可以用 PostgreSQL 管理短期、按账号授权的频道。频道成员以游戏会话为单位。应用可以用这套机制传递临时协作、观战或活动消息。房间内高频输入与状态继续使用 GNS。[Go 实现](../../server/platform/backend/realtime_streams.go)

## 游戏服务端

受信模块调用 `Store.OpenRealtimeStream`，提供 `kind`、`key`、允许加入的账号和一秒至二十四小时的寿命。模块通过自己的协议把返回的 `id` 交给玩家。`kind` 与 `key` 在同一开放期内唯一，重新开流产生新的 `id`。开流最多允许 64 个账号，最多同时容纳 64 个会话。

`RealtimeStreamMembers`、`RealtimeStreamMember` 和 `RealtimeStreamCount` 读取当前成员。游戏模块可以选择是否统计隐藏成员。`KickRealtimeStreamMember` 移除指定成员的当前订阅。账号的加入授权保持有效，需要终止整个会话组时调用 `CloseRealtimeStream`。持续的产品限制由发放流 ID 和频道授权的游戏模块决定。

`SendRealtimeStreamText` 接收 UTF-8 文本，`SendRealtimeStreamBytes` 接收任意二进制，两者都需要消息 `kind`，单条载荷最多 4 KiB。`nil` 收件名单发给当前全部成员，显式空数组不发送。定向名单使用订阅者的成员 `id`。新加入的成员从当前进度开始。每条流每秒最多接受 16 次发布。

两个发送入口共用 `streams.Publish`。它先锁定流并确定有效收件人，再分配序号并写入消息，最后推进订阅版本。整笔事务失败时，序号、消息和订阅版本一起回滚。[发布实现](../../server/platform/services/realtime/streams/publish.go)

## 玩家订阅

| 请求 | 行为 |
| --- | --- |
| `GET /v1/streams/{id}/live` | 持游戏访问令牌加入并接收 SSE。`hidden=true` 允许接收但不出现在公开成员名单。 |
| `PUT /v1/streams/{id}/members/{presence}` | 用 `status` 和 `hidden` 更新本会话的成员资料。 |
| `DELETE /v1/streams/{id}/members/{presence}` | 立即退出本会话的成员名单。 |

`snapshot` 返回流、`self`、可见 `members`、可靠消息 `cursor` 和 `resumed`。`members` 更新公开名单及本人的状态。`message` 包含 `kind`、`delivery`、所属通道的 `sequence` 和 `text` 或 Base64 `data`。`revoked` 表示会话、流或订阅已结束，连接随后关闭。

同一游戏会话使用活跃租约可接管旧连接。续读需要一起提供 `presence` 和最后应用的可靠消息序号 `after`。`reliable` 最多保留 64 条或 30 秒。`gap` 表示请求游标超出**整条流**的保留窗口，客户端应按玩法规则补齐状态。`latest` 最多保留 64 条或 5 秒，同一种类与收件集合只保留最新事件。成员租约每八秒续期，断线后最长保留二十四秒。PostgreSQL 是成员与消息的共享数据源，已有实时总线通过 PostgreSQL 或可选 Redis 通知其他宿主。

C# SDK 提供流订阅、成员更新和主动离开。真实验收覆盖两个宿主、授权、会话接管和撤回、定向载荷、补读及 Redis 回退。[C# SDK](../../client/network/Astra.Network/BackendClient.PlatformStreams.cs) · [双宿主回归](../../server/platform/backend/realtime_streams_postgres_test.go) · [Redis 回归](../../server/platform/backend/realtime_stream_redis_postgres_test.go)
