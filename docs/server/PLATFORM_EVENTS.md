# 玩家与宿主的自定义平台事件

玩法想观察“玩家打开了背包”时，可由客户端上报带字符串属性的事件。接收方可以按名称筛选。需要改变余额、背包或战斗状态的请求走各自的权威操作和事务。平台事件只在接收它的宿主进程内交付，进程退出可以丢失队列。[Go 实现](../../server/platform/backend/platform_events.go) · [C# 客户端](../../client/network/Astra.Network/BackendClient.Events.cs)

## 玩家入口

游戏会话带上 Bearer access token 调用 `POST /v1/events`。请求体只有 `name` 与可选的 `properties`。

```json
{"name":"ui.open","properties":{"view":"inventory"}}
```

`name` 上限 64 个 ASCII 字符。属性最多 16 项，键上限 48 个 ASCII 字符，每个值最多 256 字节 UTF-8 文本。名字和键至少一个字符，支持字母、数字、下划线、短横线与点。账号、会话和接收时间由服务端填写。Godot C# 可调用 `await backend.SubmitEventAsync("ui.open", new Dictionary<string, string> { ["view"] = "inventory" }, stop)`。

| 结果 | 客户端应如何解释 |
| --- | --- |
| `204` | 宿主完成接收。有处理器时已进入进程内队列。没有处理器时只进行校验和已注册的玩家钩子。 |
| `400 invalid` | 名称、属性、来源伪造字段或前置改写后的数据无法通过校验。 |
| `401 unauthorized`、`403 forbidden` | 会话无效、作用域错误，或应用前置钩子拒绝。应用还可用 `backend.HTTPError` 返回自定义拒绝原因。 |
| `429 events_busy` | 玩家钩子的并发上限或交付队列已满。本次没有入队，后置钩子没有运行。可以退避后重试。 |

网络中断可能发生在宿主接收之后、玩家收到答复之前。此时重发可能产生两个事件。SDK 不会自动重投。

## Go 注册与取消

在宿主装配阶段创建一个分派器，在创建 API 时传入 `backend.APIOptions{Events: events, …}`。处理器只由可信 Go 代码登记。可以注册多个处理器，每个收到事件及属性的独立副本。

```go
lifetime, cancel := context.WithCancel(ctx)
events, err := backend.NewPlatformEvents(lifetime, backend.PlatformEventOptions{
    QueueCapacity: 128,
    CallbackTimeout: 2 * time.Second,
    Handlers: []backend.PlatformEventHandler{onEvent},
})
if err != nil {
    cancel()
    return err
}
defer func() {
    cancel()
    events.Wait()
}()
// 将 events 传入本宿主的 APIOptions.Events。
```

1. 对玩家上报，HTTP 层先验证 `game` 会话和数据，再调用可选的 `BeforePlayer`。它收到 `Source == EventFromPlayer`、账号 ID、会话 ID 和宿主 UTC 接收时间，可以改写名称与属性，或返回错误拒绝。改写结果重新校验。前置阶段应只做判断，因为之后仍可能队列已满。
2. 接收成功后，宿主调用可选的 `AfterPlayer`。一个后台 worker 按入队顺序取事件，对每个事件按注册顺序调用 `Handlers`。后置与异步消费各自独立，消费者可能先于后置完成。后置和消费者报错或 panic 会记录警告与失败计数，已经接收的事件保留原结果，其余消费者继续运行。
3. 可信宿主通过 `events.PublishRuntime(ctx, backend.EventData{Name: "catalog.ready"})` 投递，来源固定为 `EventFromRuntime`，账号和会话留空，直接进入同一条有界队列。玩家传入相同名称时，消费者仍能通过来源区分。
4. 接收前取消的请求可停止前置钩子。事件入队后，客户端断开不会取消投递。宿主取消 `lifetime` 会取消正在处理的回调、拒绝新事件并停止取队列。回调需要遵守收到的 context。Go 无法强制终止忽略取消的应用代码。

`QueueCapacity` 取 1 至 4096，零值采用 128。存在消费端时，它限定等待交付的事件数，另外可有一条处于处理中的事件。存在玩家前置或后置钩子时，同一参数还限定同时进入玩家钩子的请求数。每个回调的 `CallbackTimeout` 默认 2 秒，上限 1 分钟，玩家钩子还受 HTTP 请求截止时间约束。`Stats()` 提供进程累计的接收数、过载拒绝数及后置或消费者错误数。多个宿主各自维护队列与计数。

## 认证实时会话的生命周期

同一个 `PlatformEventHandler` 可读取 `PlatformEvent.Realtime`。宿主在实际接受实时连接后投递 `realtime.session_started`，在断开、撤权、租约失效或正常关闭后投递 `realtime.session_ended`。事件的 `Source` 为 `EventFromRuntime`。玩家上报同名事件时没有 `Realtime` 字段。回调收到独立副本，账号、会话和角色标识来自宿主，事件不含令牌或恢复凭据。

- SSE 按已成功发送初始帧的物理连接计数。一条连接内订阅多个主题只产生同一个连接 ID 的一对事件。游戏会话 ID 和账号 ID 随事件提供。通用实时流换宿主恢复时，新连接有新 ID，并报告原有 `PresenceID` 和 `Resumed`。
- GNS 按实际发出 Welcome 的逻辑席位计数。邀请和预留不产生接入事件。网络断开后的保席期继续使用同一个 ID，恢复时投递 `realtime.session_resumed`，主动离开、保席到期、关房或权威丢失才终止。事件含房间、模式、Actor、角色标识和单席序号。

这是进程内观察接口。队列满和宿主强停可能丢事件，已有席位持久分析仍走自己的日志。正常停机时可以先关闭连接和房间，再取消事件分派器的上下文。 [SSE 双宿主回归](../../server/platform/backend/realtime_lifecycle_postgres_test.go) · [GNS 回归](../../server/platform/backend/analytics_gns_windows_test.go)

## PostgreSQL 持久分析

可信 Go 代码可以调用 `Store.RegisterAnalyticsKinds` 登记业务名称，再用 `TrackAnalytics` 写入每次发生的事件。`kind` 和 `key` 一起标识某次发生，重试应沿用原键。相同内容返回原序号，修改内容返回冲突。属性为最多 4 KiB、深度不超过 16 的 JSON 对象。`ReadAnalytics` 可按种类、玩法和房间筛选并续页，结果含十进制序号和 PostgreSQL 记录时间。事件保留三十天，由宿主维护任务分批清理。这套接口面向受信服务器代码，玩家 `POST /v1/events` 仍投递到进程内分派器。[持久实现](../../server/platform/backend/analytics.go)

集群对 `room.created` 和 `room.removed` 的记录与权威房间目录处于同一事务，宿主租约过期移除也会记录。单机宿主在房间控制路径尝试记录，数据库错误计入 `astra_local_room_analytics_failures_total`，房间照常创建与关闭。[双宿主与单机回归](../../server/platform/backend/analytics_postgres_test.go)

席位分析记录首次通过 UDP 接入的 `seat.joined`、恢复原席的 `seat.resumed` 与最终释放的 `seat.left`。接入事件以宿主成功排入 Welcome 为边界。断线保留席位时不会记录最终离开，恢复窗口到期、主动离开、关房和权威失效有各自原因。每个席位可用房间、`epoch`、`actor` 和 `seat_sequence` 还原观察顺序。事件只使用房间级标识，查询结果不含入场票、会话令牌或玩家账号 ID。

模拟循环以非阻塞方式写入有界内存队列。宿主在后台把事件追加到独立日志，再幂等写入 PostgreSQL。已落盘事件可在宿主重启后补投。队列饱和、日志拒绝及交付失败会计数和记录。进程突然退出时，尚未落盘的尾部事件可能丢失，集群仍会在租约清理时记录房间移除。[真实 GNS 回归](../../server/platform/backend/analytics_gns_windows_test.go) · [日志回归](../../server/platform/backend/analytics_seats_postgres_test.go)

运营台「分析事件」调用 `GET /v1/admin/analytics`，使用 `analytics.read`。可按 `kind`、`mode`、`room` 筛选，通过 `limit` 和 `after` 续页。受信业务自行关联的账号字段需要额外的 `accounts.read`。事件返回按 PostgreSQL 入库序号倒序，重放补投可使较早观察的事件晚于后续事件到达。[接口权限回归](../../server/platform/backend/analytics_seats_postgres_test.go)

## 对照和验证

固定版本 Nakama 的 Event API 运行玩家前置和后置钩子，固定外部来源，并把订阅者投递到进程内有界队列。其队列满时记录丢弃并让 API 正常返回。Astra 向发布者返回可见的过载结果。真实 PostgreSQL 会话和 HTTP 的测试覆盖两个玩家、运营作用域、伪造来源、拒绝与改写、慢消费者和满队列。Go 测试另验关闭、超时、panic 隔离和数据副本。[Nakama 玩家入口](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_event.go#L28-L70) · [Nakama 排队与关闭](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_event.go#L32-L69) · [Astra 验收用例](../../server/platform/backend/platform_events_test.go)
