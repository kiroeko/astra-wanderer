# 服务端功能对照与验收

实现对照本地 Colyseus `8ddb8531` 和 Nakama `e33f5e72`。Astra 复用 GameNetworkingSockets `fb56c96` 的 UDP 加密、可靠消息、拥塞控制和连接保活。表中的验收以 Astra 的 Go、PostgreSQL、C++ 模拟和 Godot 客户端为准。

本页汇总能力差距。逐项开发和验收可查[服务端能力明细](parity/README.md)，其中登记了上游入口、拆层后 Astra 的对应实现及尚待核验的范围。

下表保留审查时的 Git 基线。持续验收记录已覆盖公开队伍与实时队伍消息、好友在线状态、通用周期分数榜、运营二次验证和密码重置等后续交付。[持续验收表](parity/README.md#已交付的能力)

## 按子能力查差距

对照固定在 Astra `8f53e30`、Colyseus `8ddb8531` 和 Nakama `e33f5e72`。Nakama 矩阵有 42 行，核对服务端 132 个生产 Go 文件、90 个玩家 RPC、94 个控制台 RPC 和 50 个实时消息变体。Colyseus 矩阵有 28 行，审查其 21 个顶级包目录与整合包。两表有交集，一行也可能包含多个独立行为。这些数字说明审查范围，无法换算成缺失功能总数或开发完成率。[Colyseus 逐项矩阵](COLYSEUS_PARITY.md) · [Nakama 逐项矩阵](NAKAMA_PARITY.md)

| 需要判断的子能力 | Astra 基线能做到什么 | 尚有差距或待验收的语义 |
| --- | --- | --- |
| 锁房、满员、原票、重连 | 房间控制与运营 API 可单房开关新预留，整队原子占位，重连恢复原席 | 满员与手动关闭是两种判断，跨节点可见性和竞争时序需分别核对。见下节。 |
| 房间生命周期、消息和插件 | 串行权威 tick、入退席、动作回执、可靠提交和观察钩子 | 缺通用注册式房间 RPC、超时答复和可组合的生命周期插件。基线返回错误可关房，玩法 panic 的进程隔离还有缺口。[Colyseus 核心](COLYSEUS_PARITY.md#核心房间传输与表现) · [Nakama 房间](NAKAMA_PARITY.md#房间连接与消息分发) |
| 实时同步、回溯与表现 | 心跳测时、输入确认与重演、插值和限量外推、基于视图的命中回溯、快照与区域增量 | 缺预测生成物与权威对象配对、任意自定义字段选择可靠/覆盖式交付、可靠事件等待指定状态修订的通用机制。断线自动重试及用户态输入策略另见矩阵。[同步验收](../network/QUALITY.md) · [Colyseus 核心](COLYSEUS_PARITY.md#核心房间传输与表现) |
| 套接字与房间过载、宿主故障 | GNS 拥塞控制、有界队列、热区分包、慢席隔离、录制检查。农场可从 PostgreSQL 重开 | 缺按连接时间窗限流的调度策略及活跃战斗的完整跨宿主检查点。用一台噪声客户和一台健康客户验公平性。出招中途停进程验 NPC、Buff、输入确认和资产。[Nakama 房间](NAKAMA_PARITY.md#房间连接与消息分发) · [弱网验收](../network/QUALITY.md) |
| 大厅、匹配、部署与 Presence | 已有房间筛选、PostgreSQL 租约、整队条件匹配、跨节点 HTTP 转发与 SSE 主题通知 | 缺候选索引与可插拔匹配、筛选后大厅逐条增删、任意成员流订阅、跨进程即时唤醒、按资源水位选址及弹性供应接口。[Colyseus 跨进程](COLYSEUS_PARITY.md#跨进程分配与会话) · [Nakama 匹配](NAKAMA_PARITY.md#匹配实例和玩法扩展) |
| 玩家与资产事务、查询 | 对象 CAS、修订号、JSON 单字段索引、金币和道具领域交易、幂等流水 | 缺通用对象批读、原子批写/删除、对象级 ACL、跨资源组合提交、多币种钱包、多条件检索和排序。数据库连接池预算和提交结果不明确时的处置也需验收。[Nakama 数据](NAKAMA_PARITY.md#数据资产和经济交易) |
| 账号、队伍、好友与频道 | 邮箱找回、Steam、会话、好友与屏蔽、公会、整队匹配、聊天和持久通知 | 缺按多维主体限流、账号导出/删除、队长主动移交与踢人、频道在线成员变化、关注状态推送等独立操作。渠道登录和好友导入随发行平台选择。[Nakama 社交](NAKAMA_PARITY.md#登录账号与社交) |
| 排行、赛事、订单与权益 | 胜场榜、固定赛程、截止结算、Steam 单笔订单核验及发货 | 缺个人附近名次、周期自动重置、订阅生命周期、退款/重发对账。核对跨宿主幂等及权益变化的先后顺序。[Nakama 排行与支付](NAKAMA_PARITY.md#排行支付与运维) |
| 运营与可观测性 | 已有权限角色、封禁、审计、灰度设置、节点排空、AOI 和 tick 指标 | 缺 MFA、细粒度授权、按操作者/动作检索、客服备注、受众分群、路由级性能指标与跨进程状态检查。[Nakama 运维](NAKAMA_PARITY.md#排行支付与运维) · [Colyseus 运营](COLYSEUS_PARITY.md#持久服务运维与开发工具) |
| 新玩法开发与部署选择 | 已有 Go/C# 协议生成、真实 UDP/PostgreSQL/双节点用例和专项压测 | 缺可导入的通用玩法测试工具、路由发现与通用负载脚本入口。WebSocket/WebTransport、玩家中继、多语言解释器、替代数据库驱动按目标平台和运行方式选择。[Colyseus 工具](COLYSEUS_PARITY.md#持久服务运维与开发工具) · [Nakama 扩展](NAKAMA_PARITY.md#匹配实例和玩法扩展) |

### 单房准入的实际边界

| 场景 | 基线的行为与证据 | 与 Colyseus 的差异或验收点 |
| --- | --- | --- |
| 运营单独关闭和重开房间 | `PATCH /v1/admin/rooms/{room}/admission` 校验 Operator 权限、转发到宿主、记录审计并调用 `Room.SetAccepting`。React 运营台已有按钮。宿主排空时拒绝重开。[运营 API][admission] · [运营台][room-ui] | Colyseus 玩法可直接调用 `Room.lock()/unlock()`。Astra 已有房间级框架和运营控制，基线未找到面向房主的公开开关或在 `World.Step` 返回值中直接表达调锁的接口。[上游控制][col-room] |
| 满员与退出后再开放 | 框架以已占席位和预留数计算容量，整组成功或整组报满。有人离开或票据过期后重新计算。后台另行保存手动 `Accepting`，满员时它仍可为 true。[预留与席位][seats] | Colyseus 将容量自动锁和显式锁分别记账。Astra 查可用性须同时考虑 `Accepting` 及剩余席位。应覆盖满员、显式锁房、释放一个席位后三种组合。[上游控制][col-room] |
| 发现和指定房匹配 | 大厅 `min_seats` 同时过滤接纳状态与可用席位，常规浏览仍可展示满房或锁房。指定目标房的匹配最终由宿主预留裁决。目录快照可能落后于房间状态。[房间搜索][search] · [匹配分配][matching] | Colyseus 的自动可用房检索明确要求 `locked: false`。Astra 自由匹配会为已配成的队伍分配房间。验收可从第二宿主观察锁房、并发尝试加入，分别核对目录结果与最终裁决。[上游匹配][col-match] |
| 已发票、席位重连与重试 | 锁定阻止后续单人或整队预留，未过期的既有票仍可兑现。原席位凭重连令牌恢复。开锁前再次调用预留接口会先触发锁检查，即使已有同组票据。[席位控制][seats] · [UDP 加入][join] | 这些请求有不同凭证与过期时间。应分别验旧票成功、票只消费一次、断线在窗口内恢复、过期后拒绝，以及强制踢出后令牌失效。[席位测试][seat-tests] |

[admission]: https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/http_admin.go#L123
[room-ui]: https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/admin/src/main.jsx#L173
[seats]: https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/netcode/room_control.go#L99
[seat-tests]: https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/netcode/room_control_test.go
[join]: https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/netcode/room.go
[search]: https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/room_search.go#L99
[matching]: https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/matchmaker.go
[col-room]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/Room.ts#L1358
[col-match]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/MatchMaker.ts#L358

## 五万行的对照范围

2026-11-28 用 cloc 2.08 的 `code` 列统计三个 Git 快照。只取下表范围内的跟踪文件，跳过测试、生成源码、依赖、空行和注释。Astra 取本轮掉落优化前的 `b22debe`，方便以后以同一版本复核。各行范围有交集，表中已注明小计。

| 实现范围 | 手写有效行 | 具体包含什么 |
| --- | ---: | --- |
| Astra，`server/` 全部非测试 Go | 15,410 | 后端业务及持久化 8,967，实时房间与同步 3,810，原生适配 853，玩法 391，宿主 1,202，另两个命令 187 |
| Astra，以上加服务桥和共享模拟 | 18,694 | 自有 `server/bridge` C/C++ 851 和 `simulation/include`、`simulation/src` C++ 2,433。客户端预测 SDK、运营前端、SQL 迁移及 GNS 实现另计 |
| Nakama，`server/` 非测试 Go | 74,415 | 只取服务端目录。仓库其他目录的渠道 SDK 实现、控制台前端、外部库、生成的协议代码均在范围外 |
| Nakama，扣除 JS、Lua 专属运行时 | 47,510 | `runtime_javascript*.go` 13,224，`runtime_lua*.go` 13,681。保留其 HTTP/gRPC 处理、实时协议、控制台、共用运行时及 Go 插件 |
| Nakama，再扣除 Go 插件专属文件 | 41,343 | `runtime_go*.go` 6,167。剩余仍包含 `runtime.go` 等共享调度代码 |
| Colyseus，`packages/core/src` | 7,073 | 房间、匹配、会话、状态序列化适配和命中回溯。Schema 编码器来自单独发布的 `@colyseus/schema` |
| Colyseus，核心加选定服务端包 | 14,171 | 计 `packages/{core,auth,database,drivers,presence,room-plugins,serializer,shared-types,traefik,transport}` 下 `src` 中的生产 TypeScript，含共享类型，排除声明文件、客户端 SDK、管理 UI、开发工具及示例 |

本次差距盘点基线 `8f53e30` 以相同口径统计，`server/` 有 88 个生产 Go 文件、**16,154 行**。与扣除 JS/Lua 的 Nakama 范围相差 **31,356 行**。

完成平台与玩法拆分后，三个目录共 98 个手写生产 Go 文件、**16,366 行**。其中 `server/platform` 有 13,022 行，`server/game` 有 2,152 行，`server/cmd` 有 1,192 行。统计使用 cloc 的 Go `code` 列，排除 `*_test.go` 与 `*.pb.go`。差距矩阵仍以拆分前的提交为准，便于回到同一份源码核对具体行为。

掉落改为批量提交后，在 `c2ca3fb` 按相同口径重数，Astra 84 个手写 Go 生产文件共 **15,443** 行，加上服务桥和共享模拟共 **18,727** 行。

以 `c2ca3fb` 为对照时，排除 Lua、JS 的 Nakama 比 Astra 多 **32,100** 行。Nakama 的 `core*.go`（本次匹配 `core_*.go`）有 11,906 行领域逻辑，`api*.go` 有 5,312 行请求处理，`console*.go` 有 6,308 行运营服务，`pipeline*.go` 有 1,729 行实时消息处理。它们包含身份、权限、编排或数据库操作。删除这些文件会把提供给玩家和运营者的功能一并扣掉。Lua、JS 专属代码还承担脚本执行、类型转换与回调，按产品所需的扩展语言决定是否对标。[Nakama 的 Go 插件注册](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go.go#L138) · [Colyseus 序列化适配](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/serializer/SchemaSerializer.ts#L6)

## 可扩展的实时玩法

| 功能 | Astra 基线 | 补齐后的验收 | 参考实现 |
| --- | --- | --- | --- |
| 权威房间循环、生命周期、席位重试 | 已有固定 tick、有界队列、进出通知、整队占位、严格验票和断线重连 | 现有八人 UDP、弱网、断线和重复指令测试持续通过 | Colyseus `Room`，Nakama `MatchHandler` |
| 玩法自己的可见状态 | 已实现 `World` 自定义记录、增量传输和接收者可见性 | 双席位测试覆盖基线、变化、删除、重连和私有记录，农场通过实际 UDP 接收补丁 | Colyseus `SchemaSerializer`、`StateView` |
| 玩法指令和房间外数据 | 已有带序号的玩法指令，新增已提交状态进入 tick 的入口 | 录制与重放覆盖版本化输入，晚到的旧版本不替换新版本 | Colyseus `RoomMessages`，Nakama 对局和 RPC 注册 |
| 客户端预测与命中回溯 | 通用回滚、插值时间线、快照端点回溯与离散记录历史 | 真实 UDP 验证自定义状态、视图采样、心跳静默接回及录制重演。[实时网络对照与验收](../network/QUALITY.md) | Colyseus `Predictor`、`Rewind` |
| 持久世界与离线进度 | 已实现 `Mode.Persistent` 并接入共耕农场 | 双宿主强制中止测试验证原世界、地块、成熟时间、收据和只发一次的奖励 | Nakama `StorageWrite`，Colyseus 云存档服务 |

## 大厅、匹配与社区

| 功能 | Astra 基线 | 补齐后的验收 | 参考实现 |
| --- | --- | --- | --- |
| 可筛选的房间列表 | 已支持注册标签、空位筛选、排序和分页 | 双节点验证分页和私有可见性，子地图依旧只从父地图进入 | Colyseus `RegisteredHandler`、`LobbyRoom` |
| 可配置的队列条件 | 支持区服、人数、等级、标签与玩法声明的数值属性。每组可为属性指定自身值和接受范围 | 验证多组间双向范围约束、边界值、未知属性和组队入房 | Nakama `LocalMatchmaker`，Colyseus `QueueRoom` |
| 实时订阅 | 已实现房间、通知、匹配和授权聊天的 SSE 变更提示，Godot 接入 | 验证跨节点变更、HTTP 恢复和聊天成员权限，退出后关闭无权限的旧订阅 | Colyseus `LobbyRoom`，Nakama `Tracker`、`StreamManager` |
| 公会 | 支持开放或邀请加入、会长与干部权限、持久化公会频道，以及运营目录、成员反查、调整、转让、解散和导出。 | 双节点验收玩家邀请及退出、运营批量加入与通知、会长转让及解散后的频道权限撤销。主动申请与审批仍在明细中。[公会协议](GUILDS.md) | Nakama `api_group.go`、`pipeline_channel.go`、`console_group.go` |
| 赛事 | 支持配置赛程、报名、权威胜场和冠军奖励 | 临时 PostgreSQL 验证已入队的迟到结算、报名时间、重复计分和多宿主并发发奖。Godot 提供报名和榜单，React 提供赛程配置 | Nakama `api_tournament.go`、`leaderboard_scheduler.go` |

## 数据、运营与部署

| 功能 | Astra 基线 | 补齐后的验收 | 参考实现 |
| --- | --- | --- | --- |
| 可复用的玩法存档 | 注册集合、权限、修订及 PostgreSQL JSONB 文档。可为内部字符串或数值字段声明索引 | 真实 PostgreSQL 验证索引回填、更新、删除和读取权限，竞争写入只允许一个成功 | Nakama `api_storage.go`、`storage_index.go` |
| 运营配置和观察 | React 新增配置发布记录和表单，支持按时间生效、按账号比例分发和审计 | 双节点验证版本选择、访问权限、幂等重试与审计，运行指标接入已有 Prometheus | Colyseus `GameDatabase`、`ConfigService`，Nakama 运营接口 |
| 登录平台与支付 | 可配置 Steam 验票、账号绑定、游戏会话和已成功订单的查单发货 | 模拟 Web API 验证签发身份和拒绝退款状态，PostgreSQL 验证账号归属、金额、解绑和重复发货。真实 Steam 测试应用与凭证用于发行前联调 | Nakama `api_link.go`、`api_purchase.go`，Colyseus OAuth |
| 发布与故障恢复 | Windows x64 构建、跨节点房间、停服排空、备份恢复和多房 UDP 负载测试 | 本机同时启动多房间和真实 UDP 客户端，检查快照、输入确认和 tick 耗时。外部构建环境与公网容量各用部署记录验收 | Colyseus 服务与路由，Nakama 运行指标与排空 |

已有协议与开发数据库保持版本 v1，新能力使用新增字段和现有初始迁移。自动化验收只使用临时 PostgreSQL 与测试账号。实时记录与持久农场的入口见 [网络协议](../network/PROTOCOL.md#自定义玩法记录) 和 [后端说明](BACKEND.md#持久玩法与共耕农场)。

Windows x64 本机回环负载记录为 8 个林地房间、64 个 UDP 客户端，持续 8 秒接收 10,304 份快照。观察到 0 次超预算 tick，房间单次 tick 耗时峰值为 0.42 毫秒。[复现命令](BACKEND.md#多房间负载检查)

双人演武场的首包崩溃测试在发布击倒时强制终止宿主，使用独立连接池恢复 PostgreSQL 中的待发奖励。林地慢库验收在本节点等待数据库行锁时检查双方仍收到战斗快照和动作确认。强制结束宿主后用原日志卷重启，两位角色均能在同地图新房间领取一次各自的奖励。当前 PostgreSQL 联测用 `--drop-journal` 验证这个场景，早期 MySQL 实测保留原有测量。宿主的 tick 时长直方图可用于观察实际部署的 p95 和 p99。[演练首包验收](../../server/game/reward_publication_postgres_test.go) · [林地慢库实测](LOAD_PROFILE.md#个人掉落写入阻塞时的双人联机验收)

## 已核实的功能差距

| 领域 | Astra 当前边界 | 对照或验收 |
| --- | --- | --- |
| 战斗房故障恢复 | 同一存活宿主可重连原席位，农场可从数据库重开。当前探索房只接了角色位置等进度，宿主退出后无法在另一节点还原该帧的 NPC AI、Buff、攻击阶段和输入确认 | 这是本项目的大世界可靠性需求。验收应在出招中途终止宿主，逐项核对恢复后的权威状态。[正式玩法挂接](../../server/cmd/astra/main_windows.go) · [恢复验收条件](../network/QUALITY.md#已知边界与验收方法) |
| 匹配和大厅扩容 | 支持整队匹配与跨节点通知。同库协调匹配用一把 PostgreSQL 会话级 advisory lock，一次读最多 1,024 张候选票。Redis 为订阅定向唤醒，双宿主验证断连时回退至 PostgreSQL，恢复后重订。 | Nakama 本地匹配器按索引查询候选。继续测排队 p99、取消公平性和高负载跨宿主通知分位数。[Astra 匹配](../../server/platform/backend/match_store.go) · [Redis 故障回归](../../server/scripts/redis_live_recovery.py) · [Nakama 候选索引](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/matchmaker_process.go#L66) · [Colyseus 跨进程订阅](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/presence/redis-presence/src/index.ts#L49) |
| 玩法数据表达 | 已有九宫格、按席位可见的增量字段。嵌套对象、集合要手拆成稳定 ID 的记录。存档可按单个已声明索引等值或范围查询，排序固定 | Colyseus 接入 Schema 对象图和按席位视图。Nakama 的存档搜索支持查询表达式和已声明字段的排序。新玩法需要跨字段筛选或复杂装备状态时，这两项会影响开发成本。[Astra 字段](../../server/platform/netcode/state_schema.go) · [存档索引](../../server/platform/backend/storage_index.go) · [Nakama 查询](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/storage_index.go#L254) |
| 运营与渠道 | 已支持单次赛程结算和冠军发奖、运营权限和审计、Steam 查单发货。周期赛事自动重开、后台多因素认证、Apple/Google 订阅验证及退款跟踪尚缺 | Nakama 有周期重置调度、控制台 MFA 恢复码和移动端订阅处理。运营入口开放时可先验收 MFA，商店订阅随发行平台决定。[Astra 赛事](../../server/platform/backend/tournaments.go) · [Steam](../../server/platform/backend/steam.go) · [Nakama 赛程](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_tournament.go#L714) · [MFA](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_authenticate.go#L361) · [订阅](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_subscription.go#L521) |

对八人即时战斗，近期优先看掉落结算的尾延迟、宿主故障的恢复范围、目标部署机器的长期负载。Windows 本机短时负载已经可复现，云盘和公网需要在目标环境验收。多语言扩展、更多商店和数据库驱动可以随实际玩法与发行渠道决定。[多房间负载实测](LOAD_PROFILE.md) · [弱网、回滚与 AOI 验收](../network/QUALITY.md)
