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

### 定向断开一次游戏登录的实时连接

受信 Go 可调用 `API.DisconnectRealtimeSession(ctx, accountID, sessionID, reason)`。该操作在房间 tick 和同步回调之外调用。参数指明原游戏登录所属账号，原因可选 `DisconnectSessionRequested` 或 `DisconnectSessionMaintenance`。宿主校验游戏会话仍有效，HTTP 访问令牌和刷新令牌继续使用。同个账号的其他登录保持连接。

集群向最多 64 个当前租约有效的宿主收集该登录已建立的连接，任一宿主无法确认时停止发出请求。收集完成后，PostgreSQL 同一次提交记录准确的宿主代次、SSE 连接 ID 和 GNS 房间、席位及连接代次。返回的 `SSE` 和 `GNS` 数量表示捕获的连接数。捕获发生在各自宿主，之后建立或恢复的连接以新身份继续运行。每个宿主最多积压 128 条请求。宿主通过 Redis 提示或 PostgreSQL 轮询处理，未领取的请求三十秒过期。单机直接处理本机所捕获的连接。

SSE 先发送 `disconnected`，载荷为 `{"reason":"session_disconnected"}` 或 `{"reason":"session_maintenance"}`，随后结束连接。GNS 使用应用主动断开码 1000，保留原席位的正常恢复期限。对应的 `realtime.session_link_disconnected` 观察事件提供准确原因及原连接代次，席位分析仍按原有加入、恢复和最终离开计数。未用的入场票仍由原游戏登录使用。房间预留、匹配结果和跨房通行票沿用同一会话绑定；未绑定游戏登录的受信团队代发席位使用自己的生命周期。

真实 PostgreSQL 验证跨宿主控制、同账号另一登录、捕获失败以及新连接隔离。真实 Redis 验证断开提示和轮询回退。Windows GNS 验证当前链路断开、旧席位恢复、后继链路、未消费入场票及未绑定的代发席位。[控制实现](../../server/platform/backend/realtime_disconnect.go) · [双宿主和 Redis 验收](../../server/platform/backend/realtime_disconnect_postgres_test.go) · [GNS 验收](../../server/platform/backend/realtime_disconnect_gns_windows_test.go)

## PostgreSQL 持久分析

可信 Go 代码可以调用 `Store.RegisterAnalyticsKinds` 登记业务名称，再用 `TrackAnalytics` 写入发生的事件。记录来源为 `server`。`kind` 和 `key` 一起标识某次发生，重试应沿用原键。相同内容返回原序号，修改内容返回冲突。属性为最多 4 KiB、深度不超过 16 的 JSON 对象。事件按 PostgreSQL 记录时间保留三十天，由宿主维护任务分批清理。 [持久实现](../../server/platform/backend/analytics.go)

集群对 `room.created` 和 `room.removed` 的记录与权威房间目录处于同一事务，宿主租约过期移除也会记录。单机宿主在房间控制路径尝试记录，数据库错误计入 `astra_local_room_analytics_failures_total`，房间照常创建与关闭。[双宿主与单机回归](../../server/platform/backend/analytics_postgres_test.go)

席位分析记录首次通过 UDP 接入的 `seat.joined`、恢复原席的 `seat.resumed` 与最终释放的 `seat.left`。接入事件以宿主成功排入 Welcome 为边界。断线保留席位时不会记录最终离开，恢复窗口到期、主动离开、关房和权威失效有各自原因。每个席位可用房间、`epoch`、`actor` 和 `seat_sequence` 还原观察顺序。事件只使用房间级标识，查询结果不含入场票、会话令牌或玩家账号 ID。

模拟循环以非阻塞方式写入有界内存队列。宿主在后台把事件追加到独立日志，再幂等写入 PostgreSQL。已落盘事件可在宿主重启后补投。队列饱和、日志拒绝及交付失败会计数和记录。进程突然退出时，尚未落盘的尾部事件可能丢失，集群仍会在租约清理时记录房间移除。[真实 GNS 回归](../../server/platform/backend/analytics_gns_windows_test.go) · [日志回归](../../server/platform/backend/analytics_seats_postgres_test.go)

运营台「分析事件」调用 `GET /v1/admin/analytics`，使用 `analytics.read`。页面支持按事件类型、模式、房间 ID 和来源筛选，每条记录都显示来源。接口还接受 `account_id` 筛选，该查询和字段读取需要额外的 `accounts.read`。默认按入库序号倒序。带 `order=occurred` 时，按发生时间倒序，没有发生时间的服务端事件使用入库时间。返回十进制序号、来源、`recorded_at` 和客户端声明的 `occurred_at`。使用 `limit` 和 `after` 续页，游标绑定筛选条件和排序。 [接口权限回归](../../server/platform/backend/analytics_seats_postgres_test.go) · [客户端补发回归](../../server/platform/backend/client_analytics_postgres_test.go)

## 客户端延后上报

用当前游戏会话的 Bearer access token 调用 `POST /v1/analytics/events`。客户端可按账号缓存事件，等网络和游玩状态允许时提交。每次发生时生成一次 `id`，之后补发保持原 ID 和内容。入库归属取自经过验证的会话，来源固定为 `client`。可附上事件发生时的 `mode` 和 `room`，房间关闭后仍可上报，字段表示客户端当时观察到的上下文。

```json
{
  "events": [
    {
      "id": "e872edbc-63ee-40a1-935e-f137a52a16a4",
      "kind": "movement.sample",
      "occurred_at": "2026-11-30T12:04:01.230Z",
      "mode": "skyway",
      "properties": {"x": 15000, "y": 4200, "z": -3000}
    }
  ]
}
```

每批 1 至 32 条，请求体最多 160 KiB。`id` 最多 96 个 ASCII 键字符。`kind`、`mode`、`room` 最多 64 个。属性使用最多 4 KiB、深度不超过 16 的 JSON 对象。RFC 3339 发生时间以 UTC 微秒精度保存，`recorded_at` 由服务端在入库时记录。保留时间从入库起算，去重覆盖记录保留期。房间和席位的内置事件名由服务端使用。

| 响应 | 客户端处理 |
| --- | --- |
| `204` | 整批已提交，可以删除该批缓存。同账号、同 ID、相同时间与数据的重投也返回 `204`，保留原记录。 |
| `400 invalid` | 请求格式、字段或批量限制有误。 |
| `408 analytics_read_timeout` | 请求体读取超时。保留原批，之后重试。 |
| `409 conflict` | 同账号下同 ID 的内容发生变化，本批整体回滚。 |
| `429 analytics_busy` | 宿主的上报并发已满。保留缓存，按 `Retry-After` 退避。 |
| `503 timeout` 或连接中断 | 保留缓存并用同一批 ID 重试，结果可能已经提交。 |

每个 API 实例最多并行读取 16 个已鉴权的请求体，HTTP 在处理请求时为读包设置两秒的连接读截止时间。读完并解析后立即释放读包名额，再尝试获取两个写库名额之一。写库阶段另设两秒上限，使用一个事务提交整批。 [HTTP 接收](../../server/platform/backend/client_analytics.go) · [真实慢连接与数据库阻塞回归](../../server/platform/backend/client_analytics_postgres_test.go)

## 云桥保护区拒绝

云桥 `skyway` 的玩家试图穿越没取得钥匙的宝库时，房间保留上一次认可的位置，并在该步生效后把 `movement.protected_region_denied` 放入房间分析队列。每个席位最多每秒采一条，和席位事件共用后台日志与 PostgreSQL。`properties.tick` 是服务器作出裁决的 tick，`epoch` 和 `actor` 定位当时的席位，`detail` 包含地图和修订、拒绝原因 `vault_locked`、宝库编号，以及以毫米为单位的三个 XYZ 坐标。`before` 和 `after` 都是服务端认可的位置，拒绝时两者相同。`proposed` 是客户端提交的目的地。 [裁决与采样](../../server/game/native/spatial_expedition.go) · [宿主接线](../../server/cmd/astra/room_runtime.go)

Godot 收到位置纠偏后最多每秒保存一条 `movement.pose_corrected`。本地缓存按服务器地址和账号保存最近 32 条。登录大厅或离开房间后尝试补发，入房时暂停上报。只有整批得到确认才清掉对应缓存。该事件是客户端旁证，`snapshot_tick` 指携带确认的快照，另有 `move_sequence`、原提议和看到的认可位置。 [Godot 缓存](../../client/game/PoseCorrectionCache.cs)

在运营台打开「分析事件」，填入房间 ID，把来源选为「服务端」，再展开该条事件的属性。查看补报时选「客户端」，按同一房间、`epoch`、`actor` 和地图修订核对上下文。实际 Godot、GNS 与 PostgreSQL 的验收让一个角色从 `(12200, 0, 0)` 尝试穿越宝库到 `(19500, 0, 0)`，验证后台先查到 `vault_locked` 和实际保留的原位，重新启动同一个客户端并登录后才查到旁证。 [端到端验收](../../server/scripts/godot_skyway.py)

## 对照和验证

固定版本 Nakama 的 Event API 运行玩家前置和后置钩子，固定外部来源，并把订阅者投递到进程内有界队列。其队列满时记录丢弃并让 API 正常返回。Astra 向发布者返回可见的过载结果。真实 PostgreSQL 会话和 HTTP 的测试覆盖两个玩家、运营作用域、伪造来源、拒绝与改写、慢消费者和满队列。Go 测试另验关闭、超时、panic 隔离和数据副本。[Nakama 玩家入口](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_event.go#L28-L70) · [Nakama 排队与关闭](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_event.go#L32-L69) · [Astra 验收用例](../../server/platform/backend/platform_events_test.go)
