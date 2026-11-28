# Colyseus 源码能力对照

按具体房间、宿主、匹配、IPC 或配套包入口查阅时，可直接进入[逐项明细](parity/COLYSEUS.md)。

基线是本地 Colyseus `8ddb8531` 与 Astra `8f53e30`。下表按用户能调用、开发者能接入或运维能观察的行为划分。**已接入**表示在 Astra 的实际入口能找到对应机制，**部分**表示只能覆盖表中所列场景，**缺口**表示基线中没有找到对应入口，**按需**表示该能力服务另一种部署或产品选择。后续实现的变化记录在[服务端能力对照](CAPABILITIES.md)，基线便于按版本复核。

## 核心房间、传输与表现

| 能力 | Astra 基线与证据 | 差距或下一项验收 |
| --- | --- | --- |
| 建房、进出、整队预留、锁房、踢出、断线保留 | 已有框架和运营单房控制、容量检查、整队原子占位、一次性入房票和重连令牌。 | Astra 容量与人工开关分别判断。匹配、普通目录浏览、持票兑现的语义各异。[逐入口准入对照](CAPABILITIES.md#单房准入的实际边界) |
| 生命周期钩子、房间插件 | 部分。`netcode.RoomOptions` 有逐 tick 的 World、可靠提交、观察、可见性和生存检查。 | `RoomPlugin.ts` 支持按房间实例构建多个插件、组合生命周期与消息注册。新增策略应能独立加载，重复处理器在开服前报错。 |
| 一个玩法异常的影响范围 | 部分。`room.go` 能将返回 error 的房间单独关闭，基线的 `run`、`prepareWorld`、`finish` 会让 panic 逸出。 | `Room.ts:onUncaughtException` 提供可选的异常处理。用两间房验证工厂、Step、观察或关闭回调异常后，健康房继续回应，故障席收到关闭原因，注册名可以复用。 |
| 每席入站速率与全机公平性 | 部分。`netcode/server.go:poll` 限每轮消息数，`room.go:submit` 限席位待处理条数。 | `Room.ts:maxMessagesPerSecond` 与传输测试覆盖持续速率。验收应覆盖噪声席、健康席、重连、丢弃计数，区分吞吐预算与在途队列深度。 |
| 通用消息验证、请求与应答 | 部分。`Action` 有去重、时窗、回执，`GameClient.cs` 处理结果，业务 HTTP 另行返回数据。 | `RoomMessages.ts` 支持类型处理器、校验器、带请求 ID 的数据应答及拒绝。`RoomRequest.ts` 支持超时。验收两个并发请求、未知类型、断线取消与失败结果。 |
| 广播、定向、分包、合并、消息时序 | 已接入角色及区域的发送策略。`actor_interest.go`、`records.go`、`server.go:flush` 过滤并缓存可见视图，给小型可靠消息留通路。 | `Room.ts:batchMessages/broadcast` 允许模式显式分组和补丁后发送。Astra 缺少“依赖某个记录修订的可靠事件”的通用客户端屏障，不能从事件先到推断区域大包已拼完。 |
| 权威时间、输入队列、心跳与回滚 | 已接入。`netcode/step_inputs.go`、`rewind.go`、C# `ServerClock.cs`、`RollbackBuffer.cs` 实现确认、回滚重放、插值、短时外推与回溯。 | `core/src/input/types.ts` 还提供每类输入的缺帧填充值、按字段清洗与消费策略，`Room.ts:setFixedTimestep` 可做物理子步。Astra 现有固定输入序列与持续移动分别处理，通用策略和可选子步待需要这些语义的玩法验收。 |
| 权威可见性、增量、晚加入基线 | 已接入。`netcode/actor_interest.go`、`region_metrics.go`、`record_selection.go` 实现按九宫格、所有者、多席共享视图与晚加入基线。 | Colyseus 的 `SchemaSerializer.ts` 有共享与按客户端视图编码缓存。Astra 使用自有九宫格和分帧分页，另有 5,120 扇门与慢席实测。[区域验收](../network/OPEN_WORLD_AOI.md) |
| 玩法状态表达、字段的交付选择 | 部分。`state_schema.go` 支持 bool、int64、float64、string 与可选标量，`RoomRecord` 使用可靠更新，`Actor` 快照可替换。 | `SchemaSerializer.ts:applyPatches` 和 `applyUnreliablePatches` 所在实现支持对象图视图与独立不可靠字段流。Astra 尚需手拆集合与引用，玩法不能为任意自定义字段选择后到覆盖。验收集合插删、包乱序、重连基线与慢席。 |
| 预测对象和表现事件 | 部分。`GameClient.TryQueuePredictedAction` 可获确认或回退，`RollbackBuffer` 重演自定义逻辑。 | `sdk/src/predict/predictedSpawns.ts`、`predictedEvents.ts` 提供预测实例与权威对象配对、拒绝、超时和去重。Astra 尚无对应玩法可复用的实体配对 API。验收预测投射物确认时只出现一份。 |
| 重连策略 | 部分。席位恢复、动作序号和输入补交已在 SDK 与实际玩法测试。`GameClient.cs` 提供重连入口。 | `sdk/src/Reconnection.ts` 将自动重试次数、退避、断网发送缓冲封装在 SDK。需区分 UI 中一次重连与所有接入者能复用的重试策略，并验收遇明确拒绝及时停止。 |
| 录制与恢复 | Astra 自有确定性录制、逐 tick 摘要、前缀校验和回放定位见 `netcode/replay*.go`，持久农场可换宿主重开。 | Colyseus `utils/DevMode.ts`、`Room.ts:onCacheRoom/onRestoreRoom` 是开发期恢复。二者均不能据此宣称生产中实时战斗房可无缝移宿主。验收应强停正在施法的房间，比对另一节点的 NPC、输入确认、Buff 与资产。 |
| 转发房、WebRTC 或浏览器传输 | 按需。Astra `netcode.Transport` 与 `native/udp_windows.go` 使用 GNS，目标是原生客户端权威房。 | `rooms/RelayRoom.ts`、`bundles/colyseus/src/plugins/webrtc.ts`、`transport/` 分别提供消息中继、信令和 WebSocket/WebTransport。浏览器或玩家托管玩法可另立验收。 |

源码目录和回归入口见 [Room 核心](https://github.com/colyseus/colyseus/tree/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src)、[SDK](https://github.com/colyseus/colyseus/tree/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/sdk/src) 和 [上游整合测试](https://github.com/colyseus/colyseus/tree/8ddb8531da217eb100054fd8d869cf109cbc72ce/bundles/colyseus/test)。

## 跨进程、分配与会话

| 能力 | Astra 基线与证据 | 差距或下一项验收 |
| --- | --- | --- |
| 节点目录、负载分配、下线排空 | 已接入。`backend/room_directory.go`、`http_routing.go` 用 PostgreSQL 租约、可用模式和房间数挑选宿主，支持排空节点。 | `MatchMaker.ts:selectProcessIdToCreateRoom` 可插入选址策略，并可只跑匹配进程。Astra 缺少按地区、资源水位组合的宿主选择接口及独立匹配角色。两节点测试应能排除过载节点并解释最终选址。 |
| 节点间房间操作与 RPC | 部分。`http_routing.go:hostCall` 转发已注册的内部 HTTP 操作，`Room.OfferWorldState` 投递可合并的完整版本。 | `core/src/IPC.ts`、`MatchMaker.ts:remoteRoomCall` 支持通用请求路由。需在服务端注册有名、授权的房间指令，验证进入串行执行、超时、队满和跨宿主返回。 |
| Presence、订阅、进程间即时唤醒 | 部分。`backend/live.go` 按 750 ms 集中读取有订阅的 PostgreSQL 主题修订，以 SSE 通知客户端重新读取。 | `core/src/presence/Presence.ts`、`presence/redis-presence/src/index.ts` 含本地/Redis 实现、发布订阅、键过期、断线后重订。Astra 无可插拔跨宿主即时通知通道。验收第二宿主即刻醒来，失联后依持久修订补读。 |
| 大厅筛选与变更 | 部分。`room_search.go` 支持标签、容量、排序、分页，大厅主题改变后重新读取。 | `core/src/rooms/LobbyRoom.ts` 可给各订阅筛选器发进入、更新、移出的差异。Astra 的大厅通知未逐个投影筛选条件。验收多订阅者筛选互不干扰及漏通知后恢复。 |
| 队伍匹配、规则扩展 | 部分。`match_store.go`、`matchmaker.go` 支持持久票据、整队、条件、超时缩编；同库用命名锁扫描。 | `rooms/QueueRoom.ts` 支持可插入比较函数、等待周期放宽、组就绪回调与确认。这些是独立选项。吞吐应按多个模式同时排队测 p95/p99、取消等待与公平性。 |
| 唯一会话与活跃席位 | 部分。PostgreSQL 保证每个角色全局只有一席，GNS 断线检测和席位保留已接入。 | `bundles/colyseus/src/plugins/{unique-session,track-user-sessions,idle-kick}.ts` 另有账号/玩法范围选择、拒绝或顶替旧席、按真实应用互动踢空闲席。验收同账号多角色政策、心跳活跃但操作空闲的区别。 |
| 目录与部署适配器 | 按需。Astra 目前主库、房间目录、席位事务统一使用 PostgreSQL，节点在配置中发布自己的 HTTP/UDP 地址。 | 上游 `drivers/{redis-driver,mongoose-driver,drizzle-driver}` 对应房间目录，`traefik/src/index.ts` 注册后端路由。等价验收可采用目标游戏自己的基础设施，不要求引入同款产品。 |

参考 [匹配调度](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/MatchMaker.ts)、[Presence 接口](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/presence/Presence.ts) 和 [可选房间插件](https://github.com/colyseus/colyseus/tree/8ddb8531da217eb100054fd8d869cf109cbc72ce/bundles/colyseus/src/plugins)。

## 持久服务、运维与开发工具

| 能力 | Astra 基线与证据 | 差距或下一项验收 |
| --- | --- | --- |
| 账号、匿名升级、OAuth | 部分。`backend/auth.go`、`platforms.go`、`password_reset.go` 有邮箱、会话、找回与 Steam 身份。 | `auth/src/oauth*.ts` 和 `database/src/services/AuthService.ts` 支持匿名身份升级与 OAuth。考核账号关联、冲突、撤销与保留既有资产。 |
| 云存档、排行榜、配置 | 部分。有 PostgreSQL 角色/世界存档、对象 CAS、分页榜单、赛季和分桶配置，见 `storage.go`、`world_store.go`、`leaderboards.go`、`config_releases.go`。 | 对照 `CloudSaveService.ts` 专门的槽位 API、`LeaderboardsService.ts:aroundMe` 与 `ConfigService.ts:subscribe`。验证同一槽位并发写、按个人名次附近取数、两节点配置通知。 |
| 分群与行为事件 | 缺口。`config_releases.go` 是按账号稳定分桶，`http_admin.go` 与 `region_metrics.go` 面向运行指标。 | `SegmentsService.ts` 支持预定义受众、计数及枚举，`AnalyticsService.ts:track` 接收事件及属性。可按业务需要验收受众投放与事件查询，双方都不能只凭 track 断言已有留存或漏斗产品。 |
| 权限、审计、用户备注 | 部分。`backend/admin.go`、`http_admin.go` 有角色、封禁、审计、补发等操作。 | `ModerationService.ts` 可把版主授权限制到指定集合，`NotesService.ts` 有运营内部备注；对照实际工单需求分别验收授权边界与备注可见范围。 |
| 实时运营台与调试面板 | 部分。`admin/src/main.jsx`、`backend/http_admin.go` 支持房间与成员、踢人、节点、AOI 热点、Prometheus 与排空。 | `monitor/src/components/RoomInspect.tsx`、`playground/src/sections` 另有状态树、连接/消息交互、Presence 检查与 CPU 剖析面板。敏感工具应限定权限，验收数据脱敏与操作审计。 |
| 接口发现、测试工具 | 部分。Protobuf 统一生成 Go/C#，房间测试有内存假传输、真实 GNS、SDK、PostgreSQL、弱网与双节点故障检验。 | `core/src/router` 和 `bundles/colyseus/test/RouterOpenAPI.test.ts` 涵盖 HTTP 路由描述。`testing/src/TestServer.ts`、`Room.ext.ts` 可供新玩法复用等下一步/补丁/消息工具。Astra 缺通用 HTTP 描述与可导入的玩法测试工具包。 |
| 压测、诊断 SDK | 部分。`scripts/profile_expedition.py`、`test-network.ps1`、`test_postgresql.py` 复现正式场景，`tick_histogram.go` 与运营 API 提供数据。 | `loadtest/src/index.ts` 可加载用户压测脚本、控制客户端到达和批量重连。`sdk/src/debug` 提供状态/预测调试。Astra 可先验收同一压测入口替换两种玩法和批量断线场景。[现有硬件实测](LOAD_PROFILE.md) |
| 本地开发隧道、热重载、GeoIP | 按需。`scripts/setup.py`、Godot 与 CLI 提供本地开发路径，排空是生产能力。 | `tools`、`bundles/colyseus/src/vite.ts`、`tunnel`、`room-plugins/geoip` 分别涉及工具与开发部署、联调隧道、可选 IP 地理数据。发布前兼容旧 Schema serializer 属于本项目明确排除项。 |

参考 [数据库服务](https://github.com/colyseus/colyseus/tree/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/database/src/services)、[运维监视器](https://github.com/colyseus/colyseus/tree/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/monitor)、[测试工具](https://github.com/colyseus/colyseus/tree/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/testing)。

## 扫描范围

审查覆盖上游 `packages/` 下全部 21 个顶级目录及 `bundles/colyseus` 的源码与整合测试。下表让目录增减可在后续版本中复查。文中 Astra 的 Go 路径均相对于[审计提交的 server 目录](https://github.com/kiroeko/astra-wanderer/tree/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server)，客户端 SDK 路径相对于 `client/network/Astra.Network/`。

| 本地目录 | 审计归属 |
| --- | --- |
| `core`、`sdk`、`shared-types`、`transport` | 权威房间、同步、消息、预测、SDK、WebSocket/WebTransport 的接口与实现。 |
| `presence`、`drivers`、`traefik`、`room-plugins` | 跨进程消息、目录驱动、路由注册、GeoIP。 |
| `auth`、`database`、`admin`、`monitor` | 身份、存储、运营台、实时节点与房间检查。 |
| `playground`、`testing`、`loadtest`、`tools`、`tunnel` | 联调、测试、通用压测、工具、开发隧道。 |
| `serializer` | 此目录是 legacy schema 适配。当前实际的 Schema 适配在 `core/src/serializer`，编码器包 `@colyseus/schema` 来自仓外依赖。 |
| `example`、`greeting-banner` | 示例及启动横幅。有示例本身不代表底层具备新的能力。 |
| `better-call` | Git 子模块指针 `f075d3b` 在本地未初始化。路由集成与 OpenAPI 由本树的包装和整合测试佐证，未审查该子模块内部实现。 |
| `bundles/colyseus` | 额外覆盖房间插件、Vite 集成及跨包整合测试；未把每个测试文件算成一种能力。 |

本盘点核对源码和现有验收入口，未逐一运行 Colyseus 的 TypeScript 测试。参考项目的包可用，与 Astra 对同一行为已达到相同吞吐量或恢复保证，是不同的验收结论。
