# 开放世界联机基础设施复核

本次复核对照本地 Colyseus `8ddb8531`、Nakama `e33f5e72` 和 Colyseus 锁定的 `@colyseus/schema` 5.0.51。这里按 PC 原生客户端、即时战斗和八人开放世界实例判断优先级。此前登记的 144 / 144 指当时定义并验收的能力组。后续发现的语义差异、故障场景和上线验收记录在这里及各细项。[逐项登记](README.md) · [功能基线与行数口径](../CAPABILITIES.md)

## Astra 的现状

| 场景 | 已有实现与证据 | 当前边界 |
| --- | --- | --- |
| 房间实时战斗 | 权威固定 tick、输入确认与重演、可见角色插值、命中回溯、同一房间按九宫格发布。Go 调度先处理控制与动作回执，再给记录和快照分配发送机会。C# 与真实 GNS 已验收移动、弱网、重连和状态再同步。 | 当前玩法记录通过声明字段和有稳定 ID 的记录增量传输。原生发送接口仍使用 GNS 默认 lane。已进入该 lane 的可靠消息共用有序交付和连接带宽。[弱网实测](../../network/QUALITY.md) · [九宫格与拥塞](../../network/OPEN_WORLD_AOI.md#公共状态频繁变化时动作何时能发出) · [GNS 原生发送](../../../server/platform/core/gns/bridge/transport.cpp) |
| 大地图、热点和个人奖励 | 权威位置决定中心格和八邻格，边线交集保留订阅。共享门与谜题发给附近玩家，个人掉落按角色授权。玩法声明实际存在的区块，唤醒和休眠作为确定性输入交给玩法。 | 一个房间只有一个模拟宿主。区块索引降低同房同步量。内置探索仍逐 tick 模拟守卫，地形持久流式加载、同地图跨宿主分区、客户端美术流式加载各有自己的工程边界。[地图空间与高度](../../network/OPEN_WORLD_AOI.md#区块空间与高度) · [热点与容量](../../network/OPEN_WORLD_AOI.md#热点与容量边界) |
| 宿主退出、断线和地图门 | 演练房已有签名 GNS 双宿主强停测试。两名 C# 客户端从最近检查点回同一房间和原席位，战斗继续并提交胜利。父子地图跨房交接用 PostgreSQL 记录席位提交。真实远征宿主强停后可以从安全的已存位置重新进房。 | 演练恢复到最近检查点，检查点之后尚未持久化的模拟进度可能回退。远征强停用例验证安全重入，仍在运行的远征房才支持原席重连。其他玩法要提供各自的检查点和回放验收。[演练双宿主](../../../server/game/native/managed_authority_failover_windows_test.go) · [传送强停验收](../../../server/game/native/portal_failover_windows_test.go) · [交接事务](../../../server/platform/services/rooms/admission/passage.go) |
| 房间管理与目录 | 运营改容量、新预留开关和发票期限，与修改标签及可发现性各有入口。以操作者和请求键查询回执，按权威代次校验，有未完成操作时同房其他修改返回冲突。PG 故障测试覆盖回执、审计、续租及其他房间继续操作。 | 两组设置可一起提交一次。目录策略、审计和同一修订的回执先在 PostgreSQL 提交，权威房间随后安装。已验证的待处理变更可由有权限的另一位管理员完成或取消。原权威失效后待处理回执过期。[接口与状态](../BACKEND.md#账号角色和入房) · [两连接池回归](../../../server/platform/backend/operator_room_controls_postgres_test.go) |
| 发布与选址 | 模式族指纹包含固定 v1、发布键、有效启动规则、动作和地图。匹配筛选、远程建房、发席和演练检查点接管均要求相符。父地图和关联的子地图作为同一玩法族。运营可在宿主资源查看各节点指纹。 | 发布键由部署提供，单靠配置指纹无法证明客户端和原生构建来自同一次发布。[发布检查](../CONFIGURATION.md#宿主和传输) · [玩法族构造](../../../server/game/catalog/realtime_release.go) · [宿主选址回归](../../../server/platform/backend/host_placement_postgres_test.go) · [检查点回归](../../../server/platform/backend/room_recovery_store_postgres_test.go) |
| 运营和持久化 | 运营授权、审计、资产、公告与合作解谜进度走明确事务和查询。PostgreSQL 持久化，Redis 可选作实时唤醒，断开时保留 PostgreSQL 补读。运营临时在线通知支持跨宿主入队、原键重试和审计，玩家通过 SDK 订阅。 | `queued_feeds` 统计当下进入短期队列的连接。持久通知继续由收件箱处理。Steam 验单现有账户归属校验和幂等发货，真实商户退款和外部对账仍待发行联测。[Redis 故障恢复](../../../server/scripts/redis_live_recovery.py) · [运营通知协议](../BACKEND.md#运营公告与玩家通知) · [商店边界](NAKAMA_PROVIDERS.md#商店验证持久化和权益) |

按 `server/` 下 Git 跟踪的 Go 文件统计，`72a2b0d` 有 397 个生产文件、56,229 行代码，排除 `*_test.go`、`*.pb.go`、空行和注释，使用 cloc 2.08。C++ 模拟、原生桥、C#、React 和 SQL 单列。Nakama 扣掉 JS、Lua 专有实现的旧统计为 47,510 行。Colyseus 核心行数也需要与独立 Schema 包和配套包一起看。代码规模可用于了解维护成本，差距按双方可观察的行为和失败语义核对。[原统计口径](../CAPABILITIES.md#五万行的对照范围)

## 两边真实可观察的差异

| 上游能力 | 具体差距及采用条件 |
| --- | --- |
| Colyseus 逐席保留 | `Room.allowReconnection(client, seconds \| "manual")` 在掉线时针对该席选择期限，也可由应用结束保留承诺。Astra 已有按模式定窗口、逐席令牌校验、原席续接与权限撤销。需要逐席准入差异时，加明确期限和结束动作，并验证令牌废止、过期、回放与宿主接管。[Colyseus 实现][col-reconnect] · [Astra 重连协议](../../network/PROTOCOL.md#自动重连原席位) |
| Colyseus 组合目录更新 | `setMatchmaking` 允许一次提交容量、锁、元数据和可见性，PostgreSQL driver 可一次更新目录行。上游 Room 会先改变本机状态并通知可见性，数据库更新失败仍存在观察窗口。Astra 已支持合并更新容量、锁、期限、标签和可见性，使用同一回执及目录修订。故障测试覆盖 PostgreSQL 提交失败后未改变权威房间，以及原操作者撤权后由管理员接手。[Colyseus Room][col-listing] · [PostgreSQL driver][col-postgres] |
| Colyseus Schema 对象图与集合 | Schema 能跟踪嵌套对象、集合和引用变化。`StateView` 的优先级与 `maxPerTick` 针对已订阅的流式集合条目。该预算按条目计量。Astra 当前用标量声明、AOI、逐人视图、有界分包和可覆盖状态；玩法可把动态集合表达为稳定 ID 的记录。当前待补的是有真实热点需求的逐收件人记录优先级与预算，先度量字段大小、记录积压和关键动作延迟。[Schema 固定源码][schema-stream] · [Astra 韧性实测](../../network/OPEN_WORLD_AOI.md#公共状态频繁变化时动作何时能发出) |
| Colyseus 的开发环境与发行选择 | JavaScript 房间注册、可替换的目录及 Presence driver、浏览器传输、通用房间测试/压测工具和独立运营包都属于该生态。Astra 对应路线上有 Go 静态注册、GNS 原生运行、PostgreSQL 目录、可选 Redis、C# 测试工具和双语 React 运营台。现有产品可继续走这一套；浏览器实时入口或其他 driver 在确定平台或部署需求时各自验收。[上游工作区明细](COLYSEUS_INFRASTRUCTURE.md) · [插件和测试](COLYSEUS_COMPANIONS.md) |
| Nakama 的随包运行时 | 上游内置 Go、JavaScript、Lua、多种钩子、RPC 语境、脚本本地缓存及额外运维接口。Astra 已用类型化 Go 注册和 room hooks 开放当前玩法扩展，并通过 PostgreSQL 事务管理跨领域效果。仍缺等价的多解释器运行环境、运行时上下文面和使用上游消息体系的第三方客户端生态。[Nakama Go 登记](NAKAMA_RUNTIME.md) · [脚本差异](NAKAMA_SCRIPTING.md) · [Astra 房间扩展](../ROOM_PLUGINS.md) |
| Nakama 的身份和支付渠道 | Astra 的身份验证与验单可独立注册，Steam 已绑定账号能够登录并兑换确认的单商品订单。Nakama 内置更多登录与商店渠道、好友导入、订阅记录及渠道通知。登录方式和商户能力按发行渠道增加。若 PC 首发使用付费订单，优先做 Steam 测试应用、退款事件、对账与补偿回执，再评估移动渠道和订阅。[提供器明细](NAKAMA_PROVIDERS.md) |
| Nakama 的中继、控制面和外部服务 | 上游公开对等中继、更多 Console API、外部 LiveOps 客户端和舰队扩展点。Astra 当前权威房间由服务器计算战斗，HTTP 做控制与持久业务，UDP 直连房间。可把确有需要的观察、审计和节点供应功能逐项接入现有运营边界。需要玩家自组织中继或连接第三方平台时再独立设计权限和故障语义。[玩家与实时明细](NAKAMA_PLAYER.md) · [Console 明细](NAKAMA_CONSOLE.md) · [外部扩展](NAKAMA_RUNTIME.md) |

## 代码所有权

- `server/platform/core` 提供宿主生命周期、GNS、固定步房间、路由数据边界、AOI、回放和投递原语。可见性、循环顺序、队列容量、可靠顺序和回压属于这层。
- `server/platform/services` 持有房间目录和席位、匹配票据、账号和运营权限、社区、竞赛、资产、公告通知与配置等领域数据。调用者可传入现有事务。`server/platform/backend` 装配授权、HTTP、宿主间路由、跨领域事务和任务生命周期，`server/cmd/astra` 负责启动组合和角色选择。这些包共用一个 PostgreSQL，按负载可把匹配和房间职责分到不同运行进程。
- `server/game` 持有地图和角色配置、怪物技能与谜题的规则装配，以及战利品和赛事的调用策略。共享 C++ simulation 裁决战斗规则，Godot 客户端运行预测和表现。通用层处理“给哪个席位、何时确认、怎样合批”，玩法声明“谁有资格获得奖励、该作何种战斗裁决”。

[模块及依赖](../ARCHITECTURE.md) · [调度边界](../SCHEDULING.md)

已登记的具名 Operation 可共用请求契约、调用权限、钩子和 OpenAPI。探索状态、个人拾取和传送使用鉴权后的专用 HTTP 路由和同一个权威房间入口，暂无 Operation 元数据。后续如需把同一写操作同时暴露给客户端、RPC 和运营台，复用一次业务执行和授权检查，并在登记处说明几个入口的参数和钩子作用范围。[具名接口](../../../server/platform/backend/operations_http.go) · [探索路由](../../../server/game/http_exploration.go)

## 临近上线的优先级

开放世界动作 RPG 常用版本更新和限时活动轮换。同一活动可以复用配置修订、灰度、公告和奖励投递，地图门、谜题与组队挑战则经权威房间执行。共享结果按房间和相关区域发布。个人奖励按结果与领取角色提交，并留出运营查询和补发依据。配置回退用于控制接下来开放的内容，已发资产的修正走有审计的独立操作。活动开放时间、参与资格和奖励规则由玩法层定义。[玩法配置发布](../CONFIGURATION.md#玩法配置发布) · [奖励投递诊断](../BACKEND.md#奖励投递诊断)

1. **发布产物与节点清单。** 分别构建服务端、原生库和 PC 客户端，使用正式打包产物进行直连、多人匹配、断线续接与宿主接管。每个节点输出可查询的发布清单，核对协议、Go 可执行文件、原生库、有效模式配置和内容清单的来源。故意使用一套混合发布做负例，验证分配、恢复和实际客户端进房都在适当入口拒绝，并记录具体原因。保留当前唯一 v1。配置指纹已有实现，独立客户端产物验收与覆盖实际文件的节点清单仍待交付。[已有发布校验](../CONFIGURATION.md#宿主和传输)
2. **长时间混合负载与可串联诊断。** 复用现有 GNS 负载工具，在拟租用规格上让热点公共机关、冷区探索、八人实时战斗、个人奖励、匹配和运营读取同时发生。覆盖持续运行、峰值、单宿主退出和 PostgreSQL/Redis 短断。关联登录、匹配、发席、入房、tick 和落库的标识或追踪，测输入确认与动作回执 p95/p99、快照间隔、可靠积压、数据库锁等待、RSS 和同一奖励的有效提交次数。现有两节点和弱网用例，以及短时容量样本可以复用。跨节点贯穿追踪和实时长混合负载还未形成上线证据。[已测负载](../LOAD_PROFILE.md) · [网络测量口径](../../network/QUALITY.md)
3. **先按测量解决热点。** 若滞后主要来自已排入 GNS 的大可靠记录，先验证独立 lane 对关键回执的收益，并保留记录与依赖事件的顺序；若瓶颈确实出在热点记录编码，才加有上限的逐席记录调度。若 CPU 卡在单房模拟，再评估玩法休眠和区域权威移交。每一步验证热点附近席位、远席和弱网席位各自的 tick 与延迟，确保重连、回放和完全提交的机制继续成立。[热点实测方法](../../network/OPEN_WORLD_AOI.md#热点与容量边界)
4. **按玩法增加扩展能力。** 如果出现 PvP 赛段需要不同的掉线保留方式，可按实际玩法验收逐席策略。付费流程有明确需求时补退款恢复及对账；新增平台之前先约定所需客户端、供应商、权限和联测范围。[玩法与运营取舍](README.md#覆盖边界) · [渠道验收](NAKAMA_PROVIDERS.md#可执行的验收边界)

[col-reconnect]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/Room.ts#L2070
[col-listing]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/Room.ts#L1273
[col-postgres]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/drivers/drizzle-driver/src/PostgresDriver.ts#L218
[schema-stream]: https://github.com/colyseus/schema/blob/9e114e22ab7aaca9949c66c53127df2e02d38d64/src/encoder/StateView.ts#L898
