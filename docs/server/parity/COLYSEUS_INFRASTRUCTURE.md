# Colyseus 基础设施与发行包核对

参考 Colyseus `8ddb8531`。最初 Astra 基线为 `bc32000`，已变更的生产行为附当前实现或回归证据。本页补充房间目录驱动、消息传输、账户与数据库、运营资源和部署工具。**源码已有**表示能定位生产入口，**待验收**表示还需从实际客户端或双宿主观察结果，**按需**表示取决于产品发行目标。查阅源码和既有测例并不等同于本次实际跑过联测。[核心行为明细](COLYSEUS.md) · [房间插件与配套工具](COLYSEUS_COMPANIONS.md)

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

`packages/better-call` 的子模块固定为 `f075d3b3c8e2b21211a6796fb2176174b741a857`。`@colyseus/schema` 在 core 的依赖范围为 `^5.0.8`，锁定版本为 `5.0.51`。已从两个项目的固定源码核对行为，并对照 core 的实际接入。[子模块][gitmodules] · [core 依赖][dependencies] · [服务端 Schema 接入][serializer]

| 固定依赖 | 采用情况与待验收行为 |
| --- | --- |
| `@colyseus/schema` `5.0.51` | 支持共享引用、集合元素、动态类型反射及保留存活对象身份的重同步。每席 `StateView` 还可按元素优先级与配额逐步交付。Astra 采用 v1 Protobuf 信封、标量记录契约、原子基线和 AOI；对象图表达及逐席元素队列仍按 CL-S01、CL-S02 核对。[重同步][schema-resync] · [每席视图][schema-views] · [Astra 状态协议](../../network/STATE_SCHEMA.md) |
| `@colyseus/better-call` `1.3.4` | 固定源码可查请求校验、直接调用、HTTP 中间件和可选 OpenAPI。Astra 的独立 HTTP 匹配进程、类型化具名操作目录、输入契约和按权限生成的 OpenAPI 已验收。[路由器][better-call-router] · [输入校验][better-call-validator] · [Astra 具名操作](../OPERATIONS.md) |

## 目录与消息交付

| 编号 | 上游可观察行为 | Astra 的实现与验收 |
| --- | --- | --- |
| CL-I01 | RedisDriver 按 ID 批读时使用分批 HMGET 并略过不存在的 ID。按通用条件查询时以 HGETALL 读取目录后筛选，同时到达的查询可共享读取。Mongoose 用数据库查询、排序和按进程清理。Drizzle 独立包导出 `PostgresDriver`，按 ID 批读和条件查询在 PostgreSQL 执行。[Redis][redis-driver] · [Mongo][mongo] · [Postgres][pg] | **PostgreSQL 目录规模已验收**。1,000 和 10,000 条目录覆盖私密房、子房间、过期租约、容量筛选与分页。标签使用 GIN，找房按存活宿主查询其实际可用房，批量更新占用只在有变化时发通知。报告记录 SQL 执行计划、实际扫描及发票时延。[目录性能与复现](../LOAD_PROFILE.md#房间目录规模验收) · [排位目录参考][nakama-matches] |
| CL-I02 | `@colyseus/database` 自带 `DatabaseDriver`，可复用 GameDatabase 或调用方已有的 Drizzle 客户端，支持 pg 或 sqlite 方言。原始客户端模式可配置 shutdown 是否关闭调用者的连接。此处存取房间目录，玩家存档另有独立服务。[目录驱动][database-driver] | **已有 PostgreSQL 替代**。持久世界和席位置于共享库中。真实 PostgreSQL 验证在租约过期后可立即重新占用持久房和旧建房键，回收与续租竞争时保留仍有效的权威。强停宿主后两名玩家在存活宿主获得新席位。[租约事务](../../../server/platform/backend/room_directory_postgres_test.go) · [双宿主回归](../../../server/scripts/postgres_host_failover.py) |
| CL-I03 | RedisPresence 记录本地仍有监听者的主题，在 Redis 连接 ready 后重订阅。单个回调退出不会移除同主题其他回调。阻塞队列弹出另用连接，结束时释放，避免堵住主连接的操作。[恢复订阅][redis-presence] · [阻塞命令][redis-block] | **实时订阅恢复已验收**。Astra 使用专用 Redis 订阅连接和宿主本地观察列表。双进程先后切断 PostgreSQL、Redis 的应用 TCP 路径，验证现有 SSE 与新基线追平、Redis 自动重订、重复提示未发布额外变化、已取消订阅释放连接槽以及已取消关注保持移除。通用阻塞队列按 CL-P02 登记，宿主租约失效另见 CL-I11。[断库回归](../../../server/scripts/postgres_live_recovery.py) · [Redis 回归](../../../server/scripts/redis_live_recovery.py) |
| CL-I04 | Node ws 可挂载已有 HTTP server，共用 HTTP/WS 端口，pong 复位失活计数。uWS 在异步升级前安装中止回调。Bun 的 HTTP fetch 处理匹配后升级连接。三者提供同类 WebSocket 能力，具体运行时及断开行为分别实现。[Node ws][ws] · [uWS][uws] · [Bun][bun] | **浏览器发行按需**。Astra 通过 HTTP 请求席位、原生 GNS 建立实时连接，两个生命周期可分开验收。重点是发票后取消、握手超时与重连时的席位回收。若发行浏览器再验证浏览器到房间的同一套准入条件。[UDP 入口](../../../server/platform/core/gns/udp_windows.go) · [入房联测](../../../server/platform/backend/room_join_postgres_test.go) |
| CL-I05 | H3Client 将可靠流中的字节重组成带长度前缀的帧。不可靠帧超过运行时报告的 datagram 上限时整帧丢弃。流重组和不可靠帧超限有各自可观察结果。[可靠流重组][h3-frames] · [不可靠发送][h3-data] | **GNS 替代已验收**。同房双席通过真实 GNS，单席下行加入延迟、抖动、丢包和乱序。大快照缺片时保持完整视图，健康席继续移动和确认输入。短断流恢复可靠事件，长断流重连到原席并应用权威基线。记录 UDP 载荷与应用消息入队两层数据。[物理弱网验收](../../network/QUALITY.md#同房双席物理弱网验收) |

## 配置、账户与运营资源

| 编号 | 上游可观察行为 | Astra 的实现与验收 |
| --- | --- | --- |
| CL-I06 | `ConfigService.get/set` 接受按键注册的 Standard Schema。读取已注册键可验证数据库值并按 schema 求默认值。写入经过验证后再更新数据库、缓存和通知。表注册表另用拓扑排序发现循环及不存在的依赖。[配置服务][configs] · [建表注册表][registry] | **按键校验已交付**。玩法注册 JSON Schema 和可选默认值，宿主共享同一可验证契约。联测检查字段错误、按账号灰度和农场采收。表建模沿用显式 PostgreSQL schema。配置订阅见 CL-D03。[玩法配置](../CONFIGURATION.md#玩法配置发布) |
| CL-I07 | auth 导出注册、登录、匿名、找回密码与邮件确认端点。注册可携带已验证的原身份 token，也可调用确认邮件发送钩子。OAuth 起始及回调使用 Grant。默认房间认证可验证 JWT 并调用配置的撤销检查。[入口与房间认证][auth] · [注册及确认邮件][email] · [OAuth][oauth] | **游客升级与邮件确认已交付**。验证原角色和存档归属、并发创建、占用地址、重试、过期及旧地址验证码失效。关闭 SMTP 时仍可转正。已选用数据库会话及短期 UDP 凭证，OAuth 提供方随发行接入。[账号验收](../ACCOUNTS.md) · [平台接入](../../../server/platform/backend/platforms.go) |
| CL-I08 | admin 可声明资源列表、表单字段、关系和自定义动作。关系读取对源与目标资源执行权限检查。逐行动作验角色、取目标行、执行处理函数，再尝试记录操作审计。[资源定义][resource] · [关系查询][relations] · [动作路由][action] | **可扩展运营资源目录按需**。Astra 当前按显式运营路由和权限授权。若玩法团队需独立登记运营页，先做一个有只读关联的真实资源。验收运营前端能发现允许的资源，直接请求关联时再次验证目标权限。修改走领域操作，能追到操作者和请求。无需开放通用 SQL 编辑器。[运营 ACL](../../../server/platform/backend/http_operator_acl.go) · [运营权限指南](../OPERATOR_ACCESS.md) |
| CL-I09 | 数据库包导出的 CloudSavesPlugin 可在 join 加载、leave 保存，也支持显式检查点。LeaderboardsPlugin 可在 dispose 为当时仍在房间的客户端提交成绩，或由玩法手动提交。AnalyticsPlugin 可记录房间生命周期和显式事件。这些是对底层服务的玩法接线。[云存档][save-hook] · [榜单][score-hook] · [分析事件][analytics-hook] | **已有持久分析，玩法接线不同**。PostgreSQL 记录可信自定义事件与集群房间创建、移除，实际 GNS 初入、同席恢复和终止由有界宿主日志交付。双宿主查询验证筛选、分页、权限和重试去重。农场用世界持久化，结算走独立事务。Astra 的 `RoomPlugin` 可组合玩法行为，当前没有默认插件在每次离席自动写账号云存档，或在销房时给当时在房的玩家统一计分。[持久分析](../PLATFORM_EVENTS.md#postgresql-持久分析) · [GNS 回归](../../../server/platform/backend/analytics_gns_windows_test.go) · [双宿主回归](../../../server/platform/backend/analytics_seats_postgres_test.go) · [结算交付](../../../server/platform/backend/reward_outbox.go) |
| CL-I10 | admin 注册可选仪表板 widgets，提供全页和单 widget 刷新。数据库 SegmentsService 允许按 ID 注册业务定义。二者用途分别为运营展示、查询分群。详见 CL-D08。[仪表板][widgets] · [分群注册][segments] | **分群已交付，通用小组件按需**。Astra 运营台有独立分群目录，支持单项计数及按需分页。以实际规则验收近七天注册、游客和已创角成员。运营布局使用既有 React 页面。[玩家分群](../CONFIGURATION.md#玩家分群) |

## 部署与开发工具

| 编号 | 上游可观察行为 | 对本项目的意义 |
| --- | --- | --- |
| CL-I11 | Traefik 插件同时登记单宿主路由和全部宿主 HTTP 服务，向 Redis 写路由键并在正常关闭时撤销。HTTP provider 模式从 Redis 生成配置，Redis provider 模式还检查 keyspace 通知。[发布与关闭][traefik] | **真实代理已验收**。部署文件维护共享入口和各宿主固定 HTTP 地址。Traefik 通过 `/readyz` 分流，排空停止新分配，排空前已发票仍可接入原 GNS 宿主。强停后共享入口可用，同一大厅 SSE 移除旧房并显示新房，旧票被拒绝，两名玩家取得新票并在不同的 UDP 端点重入。公网地址验证由实际部署执行。[宿主配置](../CONFIGURATION.md#http-入口代理) · [代理回归](../../../server/scripts/postgres_proxy_routes.py) |
| CL-I12 | tools 的 listen、传输初始化和 cloud 分支能选 Bun/ws 或 Redis 适配器。包还声明 system-boot、post-deploy、report-stats 三个部署命令。PM2 部署代理在排空旧进程前检查补充进程是否开始接受连接。聚合包的 Vite 插件支持共享开发 HTTP 服务器、重新载入房间和生成生产入口。[tools][tools] · [CLI 声明][tools-cli] · [PM2 就绪检查][pm2-ready] · [Vite][vite] | **工具链替代**。Astra 的 Windows 构建与依赖脚手架、统一宿主启动 JSON、Godot 客户端和独立 React 运营前端覆盖日常开发与发布。匹配从共享目录发现补充的合格宿主并继续原批次，已通过真实进程验收。补充宿主的启动由部署方负责。PM2 和游戏 Web 开发集成随部署工作流选用。[宿主回补](../MATCHMAKING.md#集群调度) · [环境脚手架](../../../server/scripts/setup.py) · [启动配置](../CONFIGURATION.md) |
| CL-I13 | tunnel 提供登录、打开/关闭隧道和 QR 码。可从参数、环境或已有登录取凭据，启动与平台匹配的代理。五个 npm 包仅列平台发行信息，构建脚本要求另一个 routez 源码检出。[隧道 API][tunnel] · [代理构建来源][tunnel-build] | **外部开发分享服务按需**。Astra 的自托管 UDP 宿主若要供外网试玩，需要测从不同网络经真实公共地址入房。一个能打开网页的开发隧道，不足以证明原生 GNS 数据路径可达。[原生传输](../../../server/platform/core/gns/udp_windows.go) |

## 建议的验证顺序

1. **部署验证。** CL-I11 已用真实 Traefik 完成回环验证，实际环境继续核对所选公网 DNS、TLS 和 GNS 地址。
2. **分项核对数据服务。** CL-I06 已通过真实采收链路验收，CL-D03 和 CL-D04 已通过双宿主配置订阅与重置验收。CL-I07 至 CL-I10 各自按游玩及运营用例验证。

[workspace]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/pnpm-workspace.yaml
[schema-resync]: https://github.com/colyseus/schema/blob/9e114e22ab7aaca9949c66c53127df2e02d38d64/src/decoder/Decoder.ts#L129
[schema-views]: https://github.com/colyseus/schema/blob/9e114e22ab7aaca9949c66c53127df2e02d38d64/src/encoder/StateView.ts#L903
[better-call-router]: https://github.com/colyseus/better-call/blob/f075d3b3c8e2b21211a6796fb2176174b741a857/packages/better-call/src/router.ts#L106
[better-call-validator]: https://github.com/colyseus/better-call/blob/f075d3b3c8e2b21211a6796fb2176174b741a857/packages/better-call/src/validator.ts#L23
[pm2-ready]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/tools/pm2/post-deploy-agent.cjs#L259
[nakama-matches]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/match_registry.go#L380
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
