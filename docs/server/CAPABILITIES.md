# 服务端功能对照与验收

实现对照本地 Colyseus `8ddb8531` 和 Nakama `e33f5e72`。Astra 复用 GameNetworkingSockets `fb56c96` 的 UDP 加密、可靠消息、拥塞控制和连接保活。表中的验收以 Astra 的 Go、MySQL、C++ 模拟和 Godot 客户端为准。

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

掉落改为批量提交后，在 `c2ca3fb` 按相同口径重数，Astra 84 个手写 Go 生产文件共 **15,443** 行，加上服务桥和共享模拟共 **18,727** 行。

扣除 Lua、JS 后，Nakama 比 Astra 的 Go 服务仍多 **32,100** 行。Nakama 的 `core*.go`（本次匹配 `core_*.go`）有 11,906 行领域逻辑，`api*.go` 有 5,312 行请求处理，`console*.go` 有 6,308 行运营服务，`pipeline*.go` 有 1,729 行实时消息处理。它们包含身份、权限、编排或数据库操作。删除这些文件会把提供给玩家和运营者的功能一并扣掉。Lua、JS 专属代码还承担脚本执行、类型转换与回调，按产品所需的扩展语言决定是否对标。[Nakama 的 Go 插件注册](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go.go#L138) · [Colyseus 序列化适配](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/serializer/SchemaSerializer.ts#L6)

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
| 公会 | 已有开放或邀请加入的公会、会长和干部权限、持久化公会频道 | 双节点验收创建、邀请、干部授权、频道读取、退出和解散。Godot 提供公会入口与聊天频道 | Nakama `api_group.go`、`pipeline_channel.go` |
| 赛事 | 支持配置赛程、报名、权威胜场和冠军奖励 | 临时 MySQL 验证已入队的迟到结算、报名时间、重复计分和多宿主并发发奖。Godot 提供报名和榜单，React 提供赛程配置 | Nakama `api_tournament.go`、`leaderboard_scheduler.go` |

## 数据、运营与部署

| 功能 | Astra 基线 | 补齐后的验收 | 参考实现 |
| --- | --- | --- | --- |
| 可复用的玩法存档 | 注册集合、权限、修订及 MySQL JSON 文档。可为内部字符串或数值字段声明索引 | 真实 MySQL 验证索引回填、更新、删除和读取权限，竞争写入只允许一个成功 | Nakama `api_storage.go`、`storage_index.go` |
| 运营配置和观察 | React 新增配置发布记录和表单，支持按时间生效、按账号比例分发和审计 | 双节点验证版本选择、访问权限、幂等重试与审计，运行指标接入已有 Prometheus | Colyseus `GameDatabase`、`ConfigService`，Nakama 运营接口 |
| 登录平台与支付 | 可配置 Steam 验票、账号绑定、游戏会话和已成功订单的查单发货 | 模拟 Web API 验证签发身份和拒绝退款状态，MySQL 验证账号归属、金额、解绑和重复发货。真实 Steam 测试应用与凭证用于发行前联调 | Nakama `api_link.go`、`api_purchase.go`，Colyseus OAuth |
| 发布与故障恢复 | Windows x64 构建、跨节点房间、停服排空、备份恢复和多房 UDP 负载测试 | 本机同时启动多房间和真实 UDP 客户端，检查快照、输入确认和 tick 耗时。外部构建环境与公网容量各用部署记录验收 | Colyseus 服务与路由，Nakama 运行指标与排空 |

已有协议与开发数据库保持版本 v1，新能力使用新增字段和现有初始迁移。自动化验收只使用临时 MySQL 与测试账号。实时记录与持久农场的入口见 [网络协议](../network/PROTOCOL.md#自定义玩法记录) 和 [后端说明](BACKEND.md#持久玩法与共耕农场)。

Windows x64 本机回环负载记录为 8 个林地房间、64 个 UDP 客户端，持续 8 秒接收 10,304 份快照。观察到 0 次超预算 tick，房间单次 tick 耗时峰值为 0.42 毫秒。[复现命令](BACKEND.md#多房间负载检查)

双人演武场的首包崩溃测试在发布击倒时强制终止宿主，使用独立连接池恢复 MySQL 中的待发奖励。正式林地另有慢库验收，在掉落写入等待 MySQL 行锁期间验证双方继续收到战斗快照和动作确认，随后强杀宿主、用原日志卷重启，两位角色均能在同地图新房间领取一次各自的奖励。宿主的 tick 时长直方图可用于观察实际部署的 p95 和 p99。[演练首包验收](../../server/backend/reward_publication_mysql_test.go) · [林地慢库实测](LOAD_PROFILE.md#个人掉落写入阻塞时的双人联机验收)

## 已核实的功能差距

| 领域 | Astra 当前边界 | 对照或验收 |
| --- | --- | --- |
| 战斗房故障恢复 | 同一存活宿主可重连原席位，农场可从数据库重开。当前探索房只接了角色位置等进度，宿主退出后无法在另一节点还原该帧的 NPC AI、Buff、攻击阶段和输入确认 | 这是本项目的大世界可靠性需求。验收应在出招中途终止宿主，逐项核对恢复后的权威状态。[正式玩法挂接](../../server/cmd/astra/main_windows.go) · [恢复验收条件](../network/QUALITY.md#已知边界与验收方法) |
| 匹配和大厅扩容 | 已能整队匹配与跨节点通知。同库协调匹配用一把 MySQL 命名锁，一次读最多 1,024 张候选票，大厅订阅按 750 ms 轮询主题版本 | Nakama 本地匹配器按索引查询候选，Colyseus 的 Redis Presence 支持发布、订阅和断线重订。对 Astra 分别测排队 p99、取消公平性及跨宿主通知延迟。[Astra 匹配](../../server/backend/match_store.go) · [大厅订阅](../../server/backend/live.go) · [Nakama 候选索引](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/matchmaker_process.go#L66) · [Colyseus 跨进程订阅](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/presence/redis-presence/src/index.ts#L49) |
| 玩法数据表达 | 已有九宫格、按席位可见的增量字段。嵌套对象、集合要手拆成稳定 ID 的记录。存档可按单个已声明索引等值或范围查询，排序固定 | Colyseus 接入 Schema 对象图和按席位视图。Nakama 的存档搜索支持查询表达式和已声明字段的排序。新玩法需要跨字段筛选或复杂装备状态时，这两项会影响开发成本。[Astra 字段](../../server/netcode/state_schema.go) · [存档索引](../../server/backend/storage_index.go) · [Nakama 查询](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/storage_index.go#L254) |
| 运营与渠道 | 已支持单次赛程结算和冠军发奖、运营权限和审计、Steam 查单发货。周期赛事自动重开、后台多因素认证、Apple/Google 订阅验证及退款跟踪尚缺 | Nakama 有周期重置调度、控制台 MFA 恢复码和移动端订阅处理。运营入口开放时可先验收 MFA，商店订阅随发行平台决定。[Astra 赛事](../../server/backend/tournaments.go) · [Steam](../../server/backend/steam.go) · [Nakama 赛程](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_tournament.go#L714) · [MFA](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_authenticate.go#L361) · [订阅](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_subscription.go#L521) |

对八人即时战斗，近期优先看掉落结算的尾延迟、宿主故障的恢复范围、目标部署机器的长期负载。Windows 本机短时负载已经可复现，云盘和公网需要在目标环境验收。多语言扩展、更多商店和数据库驱动可以随实际玩法与发行渠道决定。[多房间负载实测](LOAD_PROFILE.md) · [弱网、回滚与 AOI 验收](../network/QUALITY.md)
