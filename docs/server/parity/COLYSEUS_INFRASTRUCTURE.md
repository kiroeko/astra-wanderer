# Colyseus 基础设施与发行包核对

参考 Colyseus `8ddb8531` 与 Astra `bc32000`。本页补充房间目录驱动、消息传输、账户与数据库、运营资源和部署工具。**源码已有**表示能定位生产入口，**待验收**表示还需从实际客户端或双宿主观察结果，**按需**表示取决于产品发行目标。查阅源码和既有测例并不等同于本次实际跑过联测。[核心行为明细](COLYSEUS.md) · [房间插件与配套工具](COLYSEUS_COMPANIONS.md)

## 固定版本包含哪些包

在参考仓库运行以下命令。第二条列出根目录以下受 Git 管理的 32 个 `package.json`，其中 26 个目录匹配工作区的 pnpm 通配符。剩下的 6 个是 5 种平台的隧道代理包装和 Cocos Creator 嵌套扩展。根清单另计。最后两条可区分子模块已登记的提交和本地检出状态。[工作区清单][workspace] · [子模块声明][gitmodules]

```powershell
git rev-parse HEAD
git ls-tree -r --name-only 8ddb8531 | rg '^.+/package\.json$'
git ls-tree 8ddb8531 packages/better-call
git submodule status
```

| 工作区包，省略 `@colyseus/` 前缀 | 可核对的入口与范围 |
| --- | --- |
| `core`、`colyseus`、`sdk`、`shared-types` | 前两项提供服务端及聚合导出。SDK 提供客户端连接、输入、响应、房间时钟与序列化器。shared-types 提供服务端与 SDK 共用的线上消息码、握手节及类型声明。预测、插值与回溯应逐端验收。[服务端导出][core] · [聚合入口][bundle] · [SDK][sdk] · [共享约定][wire] |
| `redis-driver`、`mongoose-driver`、`drizzle-driver`、`redis-presence` | 三个独立 MatchMakerDriver 和一个跨进程通信适配器。数据库包内另有第四个可选择的目录驱动。详见 CL-I01 至 CL-I03。 |
| `ws-transport`、`uwebsockets-transport`、`bun-websockets`、`h3-transport` | 分别接 Node ws、uWebSockets.js、Bun 和 WebTransport 运行时。协议处理能在仓库中审查，底层网络库由依赖提供。详见 CL-I04、CL-I05。 |
| `auth`、`database`、`admin` | 账户端点工厂、游戏数据服务与 RoomPlugin、资源驱动的运营 HTTP API 和 UI。可分别按账户、行为持久化、运营权限验收。[认证导出][auth] · [数据库插件导出][dbplugins] · [运营导出][admin] |
| `tools`、`traefik`、`tunnel`、`greeting-banner`、`example` | 启动与部署、HTTP 路由发现、开发隧道、终端欢迎信息、私有示例与测试用例。前三项详见 CL-I11 至 CL-I13。[欢迎函数][greet] · [示例清单][example] |
| `legacy-schema-serializer` | 适配器 ID 为 `schema-v2`，调用外部 Schema 的全量、增量和按连接过滤。Astra 维护单一 v1 Protobuf 与记录协议，旧 Schema 读写器不在发行范围。[适配器][legacy] · [Astra 协议](../../network/PROTOCOL.md) |
| `geoip`、`monitor`、`playground`、`testing`、`loadtest` | 扩展、检查器与测试客户端已列为 CL-X01 至 CL-X13。聚合包附带的四个插件、Cocos 嵌套扩展也在同页。[配套工具核对](COLYSEUS_COMPANIONS.md) |

`packages/better-call` 的 Git 类型为 `160000`，提交 `f075d3b3c8e2b21211a6796fb2176174b741a857`，本地 `git submodule status` 前缀为 `-`。可检查 core 和 auth 如何调用路由器，子模块内部实现留作未查。Schema 编解码核心来自外部 `@colyseus/schema`，core 声明版本范围 `^5.0.8`。当前仓库可检查 SchemaSerializer 和 SDK 的接入层。以上两处不能用本仓源码行数或包名推定内部能力。[子模块][gitmodules] · [core 依赖][dependencies] · [服务端 Schema 接入][serializer]

## 目录与消息交付

| 编号 | 上游可观察行为 | Astra 的实现与验收 |
| --- | --- | --- |
| CL-I01 | RedisDriver 按 ID 批读时使用分批 HMGET 并略过不存在的 ID。按通用条件查询时以 HGETALL 读取目录后筛选，同时到达的查询可共享读取。Mongoose 用数据库查询、排序和按进程清理。Drizzle 独立包导出 `PostgresDriver`，按 ID 批读和条件查询在 PostgreSQL 执行。[Redis][redis-driver] · [Mongo][mongo] · [Postgres][pg] | **已有 MySQL 替代**。Astra 按标签和空位在 SQL 筛选，排序再以房间 ID 打破平局。以活动租约排除失效宿主。应按实际房量测过滤查询的执行计划、扫描行数、结果耗时及对发票延迟的影响。验收混合公开、私密和过期房间时结果与权限正确，而非要求采用某个目录数据库。[目录查询](../../../server/platform/backend/room_search.go) · [租约回归](../../../server/platform/backend/room_directory_mysql_test.go) |
| CL-I02 | `@colyseus/database` 自带 `DatabaseDriver`，可复用 GameDatabase 或调用方已有的 Drizzle 客户端，支持 pg 或 sqlite 方言。原始客户端模式可配置 shutdown 是否关闭调用者的连接。此处存取房间目录，玩家存档另有独立服务。[目录驱动][database-driver] | **已有替代**。Astra 的共享 MySQL Store、目录和房间宿主有独立职责。已有测试覆盖租约过期清理和失效宿主拒绝续租。实际运维还可验证停掉一个进程后，另一宿主持续读写账号与世界，回收旧房间的席位。[房间目录](../../../server/platform/backend/room_directory.go) · [世界数据](../../../server/platform/backend/world_store.go) |
| CL-I03 | RedisPresence 记录本地仍有监听者的主题，在 Redis 连接 ready 后重订阅。单个回调退出不会移除同主题其他回调。阻塞队列弹出另用连接，结束时释放，避免堵住主连接的操作。[恢复订阅][redis-presence] · [阻塞命令][redis-block] | **已有不同的恢复路径，实际故障待验收**。Astra 的 MySQL 主题修订及 SSE 重建投影，已有测试模拟无通知的宿主租约过期。补测数据库连接真正断开后又恢复：大厅与在线列表恢复到当前状态，已经取消的订阅不重新投递，其他连接仍能接受请求。注明数据库不可用时间与重建耗时。[大厅测试](../../../server/platform/backend/room_lobby_mysql_test.go) · [在线状态](../../../server/platform/backend/presence_live.go) |
| CL-I04 | Node ws 可挂载已有 HTTP server，共用 HTTP/WS 端口，pong 复位失活计数。uWS 在异步升级前安装中止回调。Bun 的 HTTP fetch 处理匹配后升级连接。三者提供同类 WebSocket 能力，具体运行时及断开行为分别实现。[Node ws][ws] · [uWS][uws] · [Bun][bun] | **浏览器发行按需**。Astra 通过 HTTP 请求席位、原生 GNS 建立实时连接，两个生命周期可分开验收。重点是发票后取消、握手超时与重连时的席位回收。若发行浏览器再验证浏览器到房间的同一套准入条件。[UDP 入口](../../../server/platform/gns/udp_windows.go) · [入房联测](../../../server/platform/backend/room_join_mysql_test.go) |
| CL-I05 | H3Client 将可靠流中的字节重组成带长度前缀的帧。不可靠帧超过运行时报告的 datagram 上限时整帧丢弃。流重组和不可靠帧超限有各自可观察结果。[可靠流重组][h3-frames] · [不可靠发送][h3-data] | **GNS 替代，交付边界待验收**。Astra 已有稠密记录、慢接收者和恢复用例。应在真实 GNS 客户端制造热点房间和下行丢包，同时观察可靠事件、可被取代的快照和另一席的进度。实测载荷、重传与最终基线，依据本项目的线上协议判断。[记录压力回归](../../../server/platform/netcode/record_capacity_test.go) · [网络质量](../../network/QUALITY.md) |

## 配置、账户与运营资源

| 编号 | 上游可观察行为 | Astra 的实现与验收 |
| --- | --- | --- |
| CL-I06 | `ConfigService.get/set` 接受按键注册的 Standard Schema。读取已注册键可验证数据库值并按 schema 求默认值。写入经过验证后再更新数据库、缓存和通知。表注册表另用拓扑排序发现循环及不存在的依赖，这两类“注册”职责不同。[配置服务][configs] · [建表注册表][registry] | **通用玩法配置存在缺口**。Astra 启动 JSON 及可运行时调整的列举设置有各自校验。一般游戏配置发布检查键、JSON 形状、发布时间及灰度比例，未见按玩法键注册字段规则的入口。可给两个真实玩法键注册不同结构和范围，验证错误类型和缺字段不会新增发布记录。同一账号跨两宿主读到同一有效发布。保留模拟频率仅在启动时配置。[配置发布](../../../server/platform/backend/config_releases.go) · [运行时目录](../../../server/platform/backend/runtime_settings.go) |
| CL-I07 | auth 导出注册、登录、匿名、找回密码与邮件确认端点。注册可携带已验证的原身份 token，也可调用确认邮件发送钩子。OAuth 起始及回调使用 Grant。默认房间认证可验证 JWT 并调用配置的撤销检查。[入口与房间认证][auth] · [注册及确认邮件][email] · [OAuth][oauth] | **发行选择加已有替代**。Astra 已有邮件密码、找回、平台账号、数据库校验会话及短期 UDP 凭证。玩家确认邮箱所有权与游客升级的公开入口在当前源码中未见。若承诺游客试玩后保留进度，验收原角色及存档归属、已占用邮箱冲突、升级重试。若承诺确认邮箱，单验有效确认、过期、重复提交及新旧地址绑定。[账户](../../../server/platform/backend/auth.go) · [找回](../../../server/platform/backend/password_reset.go) · [平台接入](../../../server/platform/backend/platforms.go) |
| CL-I08 | admin 可声明资源列表、表单字段、关系和自定义动作。关系读取对源与目标资源执行权限检查。逐行动作验角色、取目标行、执行处理函数，再尝试记录操作审计。[资源定义][resource] · [关系查询][relations] · [动作路由][action] | **可扩展运营资源目录按需**。Astra 当前按显式运营路由和权限授权。若玩法团队需独立登记运营页，先做一个有只读关联的真实资源。验收运营前端能发现允许的资源，直接请求关联时再次验证目标权限。修改走领域操作，能追到操作者和请求。无需开放通用 SQL 编辑器。[运营 ACL](../../../server/platform/backend/http_operator_acl.go) · [运营权限指南](../OPERATOR_ACCESS.md) |
| CL-I09 | 数据库包导出的 CloudSavesPlugin 可在 join 加载、leave 保存，也支持显式检查点。LeaderboardsPlugin 可在 dispose 为当时仍在房间的客户端提交成绩，或由玩法手动提交。AnalyticsPlugin 可记录房间生命周期和显式事件。这些是对底层服务的玩法接线。[云存档][save-hook] · [榜单][score-hook] · [分析事件][analytics-hook] | **部分**。Astra 已有 RoomPlugin、世界持久化、成绩和持久事件入口。需要可复用接线时，验收同一账号断线重连之后同一轮只结算一次，明确中途退出者的业务规则。在停服重启后核对存档、成绩与应交付事件。在房间 tick 中做同步数据库 I/O 属于另一项设计决策。[房间插件](../../../server/platform/netcode/room_plugins.go) · [平台事件](../../../server/platform/backend/platform_events.go) · [结算交付](../../../server/platform/backend/reward_outbox.go) |
| CL-I10 | admin 注册可选仪表板 widgets，提供全页和单 widget 刷新。数据库 SegmentsService 允许按 ID 注册业务定义。二者用途分别为运营展示、查询分群。详见 CL-D08。[仪表板][widgets] · [分群注册][segments] | **按需**。Astra 的权限化运营 UI 与按账号稳定灰度已各有入口。若运营希望看“近期回归玩家”等动态人群，应以实际人群定义验收成员数、查询时间和权限。灰度哈希比例不能给出该问题的答案。[灰度选择](../../../server/platform/backend/config_releases.go) · [数据服务明细](COLYSEUS.md) |

## 部署与开发工具

| 编号 | 上游可观察行为 | 对本项目的意义 |
| --- | --- | --- |
| CL-I11 | Traefik 插件同时登记单宿主路由和全部宿主 HTTP 服务，向 Redis 写路由键并在正常关闭时撤销。HTTP provider 模式从 Redis 生成配置，Redis provider 模式还检查 keyspace 通知。[发布与关闭][traefik] | **部署选型**。Astra 的 HTTP 网关按租约路由，GNS 客户端使用票据对应宿主的 UDP 地址。上线前在实际代理后测试公共 API、票据中的外部地址、排空、进程异常退出和新席再分配。只有部署选定 Traefik 才需要该产品集成。[宿主路由](../../../server/platform/backend/http_routing.go) · [租约](../../../server/platform/backend/room_directory.go) |
| CL-I12 | tools 的 listen、传输初始化和 cloud 分支能选 Bun/ws 或 Redis 适配器。包还声明 system-boot、post-deploy、report-stats 三个部署命令。聚合包的 Vite 插件支持共享开发 HTTP 服务器、重新载入房间和生成生产入口。[tools][tools] · [CLI 声明][tools-cli] · [Vite][vite] | **工具链替代**。Astra 的 Windows 构建与依赖脚手架、统一宿主启动 JSON、Godot 客户端和独立 React 运营前端处理同项目的开发与发布。Go 热替换房间逻辑、PM2 和游戏 Web 开发集成只在采用相应工作流时另立任务。[环境脚手架](../../../server/scripts/setup.py) · [启动配置](../CONFIGURATION.md) |
| CL-I13 | tunnel 提供登录、打开/关闭隧道和 QR 码。可从参数、环境或已有登录取凭据，启动与平台匹配的代理。五个 npm 包仅列平台发行信息，构建脚本要求另一个 routez 源码检出。[隧道 API][tunnel] · [代理构建来源][tunnel-build] | **外部开发分享服务按需**。Astra 的自托管 UDP 宿主若要供外网试玩，需要测从不同网络经真实公共地址入房。一个能打开网页的开发隧道，不足以证明原生 GNS 数据路径可达。[原生传输](../../../server/platform/gns/udp_windows.go) |

## 建议的验证顺序

1. **先测 CL-I01、CL-I03、CL-I11 的同一次事故。** 两台宿主经真实入口开放多人房。暂时中断目录连接、恢复，然后终止其中一台宿主。记录最后一次有效发票、租约过期、旧房从大厅移除、新票成功入房的时间。跟踪同一张票和角色，检查同一角色始终只有一个权威席位。现有 MySQL 用例通过人工令租约过期验证了数据库条件，这个联测还覆盖网络隔离、实际连接池和反向代理。
2. **再测 CL-I05 的真实玩家路径。** 两个实际客户端在同一热点房活动，只劣化其中一个的下行。检查另一席的 tick 进度、可靠事件与最新可见快照，以及恢复后客户端和权威状态是否收敛。指标给出载荷层级、网络条件和观察窗口。[现有质量基线](../../network/QUALITY.md)
3. **接下来补 CL-I06 的按键校验契约。** 选择第一个确实会消费配置的玩法，从运营发布、MySQL 落库到玩法读取走完一次。错误配置在写入前可定位具体字段。CL-I07 至 CL-I10 的产品能力按游玩及运营需求分别验收。新增一种数据库或 JS 传输适配器不构成这些验收的前置条件。

[workspace]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/pnpm-workspace.yaml
[gitmodules]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/.gitmodules
[core]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/index.ts
[bundle]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/bundles/colyseus/src/index.ts
[sdk]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/sdk/src/index.ts
[wire]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/shared-types/src/Protocol.ts#L13
[auth]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/auth/src/index.ts#L40
[dbplugins]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/database/src/index.ts#L113
[admin]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/admin/src-backend/index.ts#L55
[greet]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/greeting-banner/src/index.ts#L33
[example]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/example/package.json
[legacy]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/serializer/legacy-schema-serializer/src/index.ts#L4
[dependencies]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/package.json#L54
[serializer]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/serializer/SchemaSerializer.ts
[redis-driver]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/drivers/redis-driver/src/RedisDriver.ts#L63
[mongo]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/drivers/mongoose-driver/src/index.ts#L46
[pg]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/drivers/drizzle-driver/src/PostgresDriver.ts#L95
[database-driver]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/database/src/driver.ts#L137
[redis-presence]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/presence/redis-presence/src/index.ts#L46
[redis-block]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/presence/redis-presence/src/index.ts#L232
[ws]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/transport/ws-transport/src/WebSocketTransport.ts#L168
[uws]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/transport/uwebsockets-transport/src/uWebSocketsTransport.ts#L123
[bun]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/transport/bun-websockets/src/BunWebSockets.ts#L69
[h3-frames]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/transport/h3-transport/src/H3Client.ts#L34
[h3-data]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/transport/h3-transport/src/H3Client.ts#L196
[configs]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/database/src/services/ConfigService.ts#L95
[registry]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/database/src/schemas/registry.ts#L44
[email]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/auth/src/endpoints.ts#L108
[oauth]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/auth/src/oauth-endpoints.ts#L127
[resource]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/admin/src-backend/catalog/define-resource.ts#L92
[relations]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/admin/src-backend/catalog/relations-endpoint.ts#L97
[action]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/admin/src-backend/catalog/action-endpoint.ts#L12
[save-hook]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/database/src/plugins/cloud-saves.ts#L85
[score-hook]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/database/src/plugins/leaderboards.ts#L89
[analytics-hook]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/database/src/plugins/analytics.ts#L74
[widgets]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/admin/src-backend/dashboard/endpoint.ts#L29
[segments]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/database/src/services/SegmentsService.ts#L55
[traefik]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/traefik/src/index.ts#L51
[tools]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/tools/src/index.ts#L192
[tools-cli]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/tools/package.json
[vite]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/bundles/colyseus/src/vite.ts#L270
[tunnel]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/tunnel/src/index.ts#L82
[tunnel-build]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/tunnel/scripts/build-agents.sh#L10
