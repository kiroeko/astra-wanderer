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

## PostgreSQL 持久分析

可信 Go 代码可以调用 `Store.RegisterAnalyticsKinds` 登记业务名称，再用 `TrackAnalytics` 写入每次发生的事件。`kind` 和 `key` 一起标识某次发生，重试应沿用原键。相同内容返回原序号，修改内容返回冲突。属性为最多 4 KiB、深度不超过 16 的 JSON 对象。`ReadAnalytics` 可按种类、玩法和房间筛选并续页，结果含十进制序号和 PostgreSQL 记录时间。事件保留三十天，由宿主维护任务分批清理。这套接口面向受信服务器代码，玩家 `POST /v1/events` 仍投递到进程内分派器。[持久实现](../../server/platform/backend/analytics.go)

集群对 `room.created` 和 `room.removed` 的记录与权威房间目录处于同一事务，宿主租约过期移除也会记录。单机宿主在房间控制路径尝试记录，数据库错误计入 `astra_local_room_analytics_failures_total`，房间照常创建与关闭。房间已经建立时的玩家接入、离开和重连属于另一类事件。[双宿主与单机回归](../../server/platform/backend/analytics_postgres_test.go)

## 对照和验证

固定版本 Nakama 的 Event API 运行玩家前置和后置钩子，固定外部来源，并把订阅者投递到进程内有界队列。其队列满时记录丢弃并让 API 正常返回。Astra 向发布者返回可见的过载结果。真实 PostgreSQL 会话和 HTTP 的测试覆盖两个玩家、运营作用域、伪造来源、拒绝与改写、慢消费者和满队列。Go 测试另验关闭、超时、panic 隔离和数据副本。[Nakama 玩家入口](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_event.go#L28-L70) · [Nakama 排队与关闭](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_event.go#L32-L69) · [Astra 验收用例](../../server/platform/backend/platform_events_test.go)
