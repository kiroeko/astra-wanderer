# Astra Wanderer

Astra Wanderer 是一个开发中的 2D 开放世界多人角色扮演游戏。目前 Windows x64 客户端可进行双人港湾演练、八人林地探索和共耕农场。Godot 客户端和 Go 权威房间共享 C++ 战斗规则，角色、持久世界和资产保存在 PostgreSQL。

## 从这里开始

- **本地试玩**　准备 Godot .NET、构建原生库、启动两个窗口或导出 Windows 试玩包。[构建环境](docs/server/README.md#windows-x64-构建) · [试玩与导出](docs/client/README.md)
- **配置服务器**　在 `server/configs/config.local.json` 选择数据库、启用的玩法、创角模板、奖励与房间频率。运行 `go -C server run ./cmd/astra check-config` 可在开服前查看实际设置。[启动 JSON 指南](docs/server/CONFIGURATION.md) · [可复制的配置模板](server/configs/config.example.json)
- **框架与玩法**　通用 Go 模块、项目玩法和启动程序各有独立入口。[目录分层与部署设计](docs/server/ARCHITECTURE.md) · [联机实现范围](docs/server/ARCHITECTURE.md#联机实现范围) · [分层与同步调度](docs/server/SCHEDULING.md) · [能力对照与验收](docs/server/parity/README.md#当前进度估计)
- **运行与运维**　初始化 PostgreSQL，部署 HTTP 和 UDP 服务，使用 React 运营台调整匹配、管理房间及查看指标。[Linux x64 构建](docs/server/README.md#linux-x64-构建) · [部署与备份](docs/server/BACKEND.md) · [运营台](docs/admin/README.md) · [Steam 退款、订阅和对账](docs/server/COMMERCE.md) · [账号云存档](docs/server/DATA.md#账号云存档槽) · [玩家分群与配置发布](docs/server/CONFIGURATION.md#玩家分群)
- **八人合作首版**　地图分块流送、客户端预判、世界结算与发行验收。[首版实现与验收边界](docs/server/FIRST_RELEASE.md)

## 开发文档

| 领域 | 源码 | 文档 |
| --- | --- | --- |
| 服务端与持久化 | [Go 服务端](server/) | [目录与构建](docs/server/README.md) · [框架与玩法分层、同步调度](docs/server/SCHEDULING.md) · [数据所有权与存储](docs/server/DATA.md) · [个人世界与队伍重进](docs/server/PLAYER_WORLDS.md) · [玩家账号与邮箱](docs/server/ACCOUNTS.md) · [队伍](docs/server/PARTIES.md) · [匹配玩法扩展](docs/server/MATCHMAKING.md) · [通用分数榜](docs/server/LEADERBOARDS.md) · [周期赛事](docs/server/TOURNAMENTS.md) · [平台事件](docs/server/PLATFORM_EVENTS.md) · [能力对照与验收](docs/server/CAPABILITIES.md) · [多房间硬件与延迟实测](docs/server/LOAD_PROFILE.md) |
| 实时联网 | [房间库](server/platform/core/netcode/) · [Protobuf](network/) · [C# SDK](client/network/) | [协议与时序](docs/network/PROTOCOL.md) · [通用实时流](docs/server/REALTIME_STREAMS.md) · [房间插件](docs/server/ROOM_PLUGINS.md) · [房间检查](docs/server/ROOM_INSPECTION.md) · [SDK 房间测试](docs/server/ROOM_TESTING.md) · [开放世界九宫格与热点](docs/network/OPEN_WORLD_AOI.md) · [区块驻留和地形预取](docs/network/WORLD_RESIDENCY.md) · [字段与对象图接入](docs/network/STATE_SCHEMA.md) · [状态图设计决策](docs/network/STATE_GRAPH_DESIGN.md) · [逐席预算与 GNS 分流](docs/network/SEND_SCHEDULING.md) · [预测、回溯与弱网验收](docs/network/QUALITY.md) · [实战动作计时](docs/network/ACTION_TRACE.md) · [录制与回放](docs/server/REPLAY.md) |
| 游戏模拟 | [C++ 模拟](simulation/) · [Go 玩法](server/game/) | [模拟边界](docs/simulation/README.md) · [角色、属性与 Buff 协议](docs/simulation/PROTOCOL.md) · [NPC 行为树](docs/simulation/BEHAVIOR_TREE.md) |
| 客户端与美术 | [Godot 工程](client/game/) | [客户端与操作](docs/client/README.md) · [美术资源](docs/client/ART.md) |
| 运营工具 | [React 前端](admin/) | [运营台的启动与使用](docs/admin/README.md) · [具名操作与接口浏览](docs/server/OPERATIONS.md) · [权限模板](docs/server/OPERATOR_ACCESS.md) · [运营人员与邀请](docs/server/OPERATOR_STAFF.md) · [账号和好友关系](docs/server/SOCIAL.md) · [公会管理](docs/server/GUILDS.md) · [宿主生效配置](docs/server/HOST_CONFIGURATION.md) · [宿主资源与 CPU 采样](docs/server/HOST_RESOURCES.md) |

项目的详细说明统一维护在 [docs/](docs/)。

PostgreSQL 与 Redis 的切换进度、测试方式及合入条件集中记录在 [数据库切换](docs/server/POSTGRESQL_MIGRATION.md)。
