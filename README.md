# Astra Wanderer

Astra Wanderer 是一个开发中的 3D 开放世界多人角色扮演游戏。Windows x64 客户端可进入云桥试炼，体验沿坡道登桥、低空飞行和同房协作。试玩还包括港湾演练、林地探索和共耕农场。Go 房间负责玩法裁决，Godot 负责本地场景，双方通过同一个 C++ 原生库查询三维空间。角色、持久世界和资产保存在 PostgreSQL。

## 从这里开始

- **玩法需求**　查看按模块整理的世界、任务、角色成长、装备、常用配队、秘境、背包、食物和游戏内邮件规则。[需求索引](docs/requirements/README.md) · [首发规则与验收复核](docs/requirements/RULES_AUDIT.md) · [共用玩法规则](docs/requirements/COMMON_RULES.md) · [服务端实现差异清单](docs/server/REQUIREMENTS_GAPS.md) · [原清单验收](docs/server/REVIEW_ACCEPTANCE.md) · [角色成长](docs/requirements/CHARACTERS.md) · [角色装备](docs/requirements/EQUIPMENT.md) · [食物与 Buff](docs/requirements/FOOD.md)
- **共享背包**　配置物品与容量，查看库存、奖励及附件接口。[背包与邮件服务端指南](docs/server/INVENTORY.md)
- **本地试玩**　准备 Godot .NET、构建原生库、启动两个窗口或导出 Windows 试玩包。[构建环境](docs/server/README.md#windows-x64-构建) · [试玩与导出](docs/client/README.md)
- **配置服务器**　在 `server/configs/config.local.json` 选择数据库、启用的玩法、创角模板、奖励与房间频率。运行 `go -C server run ./cmd/astra check-config` 可在开服前查看实际设置。[启动 JSON 指南](docs/server/CONFIGURATION.md) · [可复制的配置模板](server/configs/config.example.json)
- **框架与玩法**　通用 Go 模块、项目玩法和启动程序各有独立入口。[目录分层与部署设计](docs/server/ARCHITECTURE.md) · [联机实现范围](docs/server/ARCHITECTURE.md#联机实现范围) · [分层与同步调度](docs/server/SCHEDULING.md) · [能力对照与验收](docs/server/parity/README.md#当前进度估计)
- **运行与运维**　初始化 PostgreSQL，部署 HTTP 和 UDP 服务，使用 React 运营台调整匹配、管理房间及查看指标。[生成部署压缩包](docs/server/DOCKER.md#生成部署压缩包) · [Docker Compose](docs/server/DOCKER.md) · [公网单机部署](docs/server/DOCKER.md#公网单机部署与运营台) · [Linux 构建](docs/server/README.md#linux-构建) · [部署与备份](docs/server/BACKEND.md) · [运营台](docs/admin/README.md) · [Steam 退款、订阅和对账](docs/server/COMMERCE.md) · [账号云存档](docs/server/DATA.md#账号云存档槽) · [玩家分群与配置发布](docs/server/CONFIGURATION.md#玩家分群)
- **八人合作首版**　地图分块流送、客户端预判、世界结算与发行验收。[首版实现与验收边界](docs/server/FIRST_RELEASE.md)
- **三维探索**　地形流送、按需模拟、权威战斗与永久地图交接。[云桥地图与实现约定](docs/network/SPATIAL_WORLD.md)
- **玩法配置**　配置角色属性、技能和装备，为任务节点配置道具条件，为商城配置账号货币商品。[角色养成与接口](docs/server/CHARACTER_GROWTH.md) · [世界与任务](docs/server/CONFIGURATION.md#世界与任务) · [商城兑换](docs/server/CONFIGURATION.md#商城兑换)
- **移动与玩家行为**　[三维开放世界的移动归属](docs/server/ARCHITECTURE.md#三维开放世界的移动归属) · [客户端埋点延后上报](docs/server/PLATFORM_EVENTS.md#客户端延后上报) · [查询云桥保护区拒绝](docs/server/PLATFORM_EVENTS.md#云桥保护区拒绝)

## 服务端模块设计标准

Astra 的服务端以复用账号、角色和实时房间能力来接入不同玩法为目标。`platform/services` 是平台领域模块层，`platform/application` 负责跨域用例，`backend` 负责装配，`game` 定义玩法。[服务端分层](docs/server/ARCHITECTURE.md#目标代码目录)

- **用实际接入检验复用。** 共用规则的新地图通过配置接入。已有平台能力覆盖需求时，新玩法只需增加玩法实现，并在 `game/catalog` 注册。
- **核心能独立构建和测试。** 房间引擎通过 `World` 和 `Transport` 接入实现。关闭 Go workspace 后，`platform` 仍应能独立构建和测试。
- **领域模块保证数据规则。** 普通命令在模块内完成锁定、写入和副作用。需要共同提交的用例持有一个事务，经领域写入口提交各自的数据。以 PostgreSQL 回归验证失败回滚、同键重试和选装组合。[领域写入口与事务](docs/server/ARCHITECTURE.md#领域写入口与事务)
- **用独立装配验证服务复用。** `server/game` 主包用领域类型和房间权限接口表达玩法，Astra 入口负责接入宿主。竞速服从空库装配账号榜。独立对战服从空库装配生产房间、持久席位和匹配，接自己的 Go 世界规则并通过 GNS 联机。[玩法依赖边界](docs/server/ARCHITECTURE.md#玩法与房间适配) · [独立对战服](docs/server/MODULES.md#运行独立对战服) · [交付验收记录](docs/server/MODULES.md#候选验收记录)

## 开发文档

| 领域 | 源码 | 文档 |
| --- | --- | --- |
| 服务端与持久化 | [Go 服务端](server/) | [目录与构建](docs/server/README.md) · [框架与玩法分层、同步调度](docs/server/SCHEDULING.md) · [数据所有权与存储](docs/server/DATA.md) · [个人世界与队伍重进](docs/server/PLAYER_WORLDS.md) · [玩家账号与邮箱](docs/server/ACCOUNTS.md) · [队伍](docs/server/PARTIES.md) · [匹配玩法扩展](docs/server/MATCHMAKING.md) · [通用分数榜](docs/server/LEADERBOARDS.md) · [周期赛事](docs/server/TOURNAMENTS.md) · [平台事件](docs/server/PLATFORM_EVENTS.md) · [能力对照与验收](docs/server/CAPABILITIES.md) · [多房间硬件与延迟实测](docs/server/LOAD_PROFILE.md) |
| 实时联网 | [房间库](server/platform/core/netcode/) · [Protobuf](network/) · [C# SDK](client/network/) | [协议与时序](docs/network/PROTOCOL.md) · [通用实时流](docs/server/REALTIME_STREAMS.md) · [房间插件](docs/server/ROOM_PLUGINS.md) · [房间检查](docs/server/ROOM_INSPECTION.md) · [SDK 房间测试](docs/server/ROOM_TESTING.md) · [开放世界九宫格与热点](docs/network/OPEN_WORLD_AOI.md) · [区块驻留和地形预取](docs/network/WORLD_RESIDENCY.md) · [字段与对象图接入](docs/network/STATE_SCHEMA.md) · [状态图设计决策](docs/network/STATE_GRAPH_DESIGN.md) · [逐席预算与 GNS 分流](docs/network/SEND_SCHEDULING.md) · [预测、回溯与弱网验收](docs/network/QUALITY.md) · [实战动作计时](docs/network/ACTION_TRACE.md) · [录制与回放](docs/server/REPLAY.md) |
| 玩法实现 | [Go 玩法](server/game/) · [Godot 工程](client/game/) | [玩法模块与数据归属](docs/server/GAMEPLAY_MODULES.md) · [服务端设计与验收](docs/server/GAMEPLAY_DESIGN.md) · [首版实现与验收边界](docs/server/FIRST_RELEASE.md) |
| 游戏模拟 | [C++ 模拟](simulation/) · [Go 玩法](server/game/) | [模拟边界](docs/simulation/README.md) · [角色、属性与 Buff 协议](docs/simulation/PROTOCOL.md) · [NPC 行为树](docs/simulation/BEHAVIOR_TREE.md) |
| 客户端与美术 | [Godot 工程](client/game/) | [客户端与操作](docs/client/README.md) · [美术资源](docs/client/ART.md) |
| 运营工具 | [React 前端](admin/) | [运营台的启动与使用](docs/admin/README.md) · [具名操作与接口浏览](docs/server/OPERATIONS.md) · [权限模板](docs/server/OPERATOR_ACCESS.md) · [运营人员与邀请](docs/server/OPERATOR_STAFF.md) · [账号和好友关系](docs/server/SOCIAL.md) · [公会管理](docs/server/GUILDS.md) · [宿主生效配置](docs/server/HOST_CONFIGURATION.md) · [宿主资源与 CPU 采样](docs/server/HOST_RESOURCES.md) |

项目的详细说明统一维护在 [docs/](docs/)。

PostgreSQL 与 Redis 的切换进度、测试方式及合入条件集中记录在 [数据库切换](docs/server/POSTGRESQL_MIGRATION.md)。
