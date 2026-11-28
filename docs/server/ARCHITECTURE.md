# 服务端分层与运行边界

Astra 保留两个 Go 模块和一套 PostgreSQL。平台模块可独立构建，项目模块提供 Astra 的玩法与生产入口。Go 包是编译和可见性边界，一个包可以包含多个类型、函数、处理器和测试。服务端可执行程序、进程和部署节点有各自的边界。

## 多人服务器的参考做法

- Nakama 将一场权威对局的状态和固定频率循环交给一个宿主。匹配完成后可以创建对局，玩家随后加入指定对局。[Nakama 权威多人模式](https://heroiclabs.com/docs/nakama/concepts/multiplayer/authoritative/) · [匹配流程](https://heroiclabs.com/docs/nakama/concepts/multiplayer/matchmaker/)
- GameLift 将匹配与选址、宿主就绪及游戏连接分别处理。客户端取得分配结果后直接连接游戏宿主。选址可以按照宿主容量和延迟作决定。[GameLift 宿主与会话分配](https://docs.aws.amazon.com/gameliftservers/latest/developerguide/gamelift-howitworks.html)
- Riot 为权威步进设置比 tick 间隔更严格的运行预算。剩余时间留给长尾、系统调度和其他工作。Astra 按实际频率和房间密度测量自己的预算。[Riot 服务端帧预算](https://playvalorant.com/en-gb/news/dev/how-we-got-to-the-best-performing-valorant-servers-since-launch/)

据此，Astra 的一间实时房在任一时刻只有一个权威。输入、C++ 模拟、AOI 和快照发送都留在该宿主。匹配、发席位、跨房交接和运营控制可以使用现有跨宿主调用。普通 tick 使用房内已取得的数据。必须早于公开结果提交的持久意图使用有期限的提交路径，后续奖励交付由后台独立处理。[当前房间和同步边界](SCHEDULING.md) · [房间准入](ROOM_PLUGINS.md)

## 核心层已落地

`server/platform/core` 包含七个生产 Go 包。下表以 Windows 生产构建列出标准库以外的直接依赖。手写 Go 代码行用 cloc 2.08 统计，省略测试、生成代码与 C++ 原生桥。

| 包 | 手写 Go 代码行 | 直接依赖 |
| --- | ---: | --- |
| `gns` | 223 | `core/netcode`。原生桥依赖 GameNetworkingSockets |
| `hostlifecycle` | 56 | Go 标准库 |
| `hoststats` | 502 | Go 标准库 |
| `livebus` | 126 | `go-redis/v9` |
| `netcode` | 6,540 | `core/wire`、Protobuf |
| `outbox` | 426 | bbolt |
| `wire` | 0 | Protobuf，Go 代码由 v1 协议生成 |
| 合计 | 7,873 | |

可用 `go -C server/platform build ./core/...` 单独构建核心层，用 `go -C server/platform test ./core/...` 检查核心实现和包依赖。依赖测试也会读取当前系统未编译的 Go 文件，核心层的仓库内引用必须指向 `core` 下的包。[包依赖测试](../../server/platform/core/architecture_test.go) · [原生装配入口](../../server/bridge/CMakeLists.txt)

从 `server/platform/core/gns/bridge` 可构建独立传输库，从 `server/bridge` 可构建产品用的 GNS 与模拟组合桥。独立库用可靠与不可靠消息验证传输，组合桥用真实 PostgreSQL、Redis 和 C# 客户端验证房间准入、断开与宿主关闭。[独立传输测试](../../server/platform/core/gns/standalone_windows_test.go) · [C# 联机回归](../../server/game/native/backend_udp_windows_test.go)

## 目标代码目录

```text
server/
  go.mod
  platform/
    go.mod
    core/
      netcode/ gns/ wire/
      hostlifecycle/ hoststats/ outbox/ livebus/
    services/
      rooms/ identity/ community/
      competition/ economy/ liveops/
  game/
    catalog/ combat/ exploration/ farm/ native/
  cmd/astra/
```

| 责任 | 数据与边界 |
| --- | --- |
| `platform/core` | 权威循环、连接与传输、宿主控制、可靠投递机制。处理 Actor、tick、载荷和交付承诺。 |
| `platform/services` | 可复用领域能力。身份负责登录与凭据，房间服务负责目录与席位，竞赛负责周期和成绩，经济负责钱包与账本，社区和运营各自负责其数据与权限。 |
| `server/game` | Astra 的创角模板、状态格式、技能与掉落规则、房间内容和游戏表。自行选择使用哪些平台能力。 |
| `cmd/astra` | 从启动 JSON 装配共享依赖、平台服务与游戏目录，选择节点角色，管理运行与关闭。 |

Go 依赖由玩法指向平台服务和核心，由平台服务指向核心。引擎调用游戏逻辑时使用核心定义的世界契约。领域间共享事务时由协调者显式调用各自的窄入口。例子是提交比赛结果后通过竞赛入口记分，通过经济入口持久化发奖义务。账号归档和删除由身份层协调，各数据拥有方在同一快照或事务内处理自己的数据。[现有世界契约](../../server/platform/core/netcode/world.go) · [现有跨域奖励事务](../../server/platform/backend/economy.go) · [归档扩展](../../server/platform/backend/account_export.go)

拆包时记录每个包的手写生产代码量、直接依赖、路由与数据所有者、后台任务和应用层协作入口。包的规模与需要一起变更的职责对应。可以一起验收的路由、规则、存取和任务随同一领域移动。使用 Go 的导出边界和依赖图验证核心可独立构建，以及平台源码独立于 Astra。项目维持当前唯一的 v1 协议和初始数据库结构。

## 运行与扩展

日常试玩可用组合节点。需要横向扩展时，沿用匹配节点与房间节点的角色设置，先独立分配对局宿主资源。房间内动作保持直接的 GNS 数据路径。一个房间的状态只由当前租约代次写入，接管需要先对齐检查点、席位和输入进度。AOI 管理房间内哪些对象发给谁，世界实例或区域交接是另一层权威分配，由玩法明确交接时机。[宿主角色](CONFIGURATION.md#宿主和传输) · [开放世界 AOI](../network/OPEN_WORLD_AOI.md)

判断模块是否需要独立部署时，看它是否需要独立扩容、故障隔离或发布时间。房间计算、匹配与 HTTP 控制面已有独立运行的需求。好友、公告和赛事可先保留同进程的 Go 调用和 PostgreSQL 事务。后台任务分别管理超时与并发量，验证一条持久写入卡住时，其他任务和权威房间仍能推进。

## 已迁移的领域包

| Go 包 | 手写生产代码 | 直接依赖 | 路由、数据与任务 |
| --- | ---: | --- | --- |
| `services/liveops/announcements` | 191 行（cloc） | Go 标准库 | 负责公告文本规则、分页读取、幂等发布、定向公告清理和每批 128 人的持久投递。平台 HTTP 层装配运营授权与脱敏审计。面向玩家的收件箱仍使用现有通知表。 |
| `services/competition/seasons` | 117 行（cloc） | Go 标准库 | 持有赛季表的创建、同模式重叠校验、翻页、按 ID 校验模式和按结算时间归属分数。运营授权与签名游标由平台 HTTP 层装配。 |
| `services/competition/scoring` | 78 行（cloc） | Go 标准库 | 通用分数榜和赛事共用主分、次分的排序规则、更新和整数边界。 |
| `services/competition/schedule` | 48 行（cloc） | Go 标准库、gronx | 通用分数榜和周期赛事共用 UTC 时间桶、Cron 校验与时间边界计算。 |

发布在授权事务中调用公告包，只有第一次写入才同时登记审计。投递在同一事务追加玩家通知、提交实时唤醒修订并保存游标。后台任务在调用方保持自己的超时与轮询节奏。双宿主 PostgreSQL 与 Redis 验证了定向和全服投递、续页、幂等、软删除与实时唤醒。[公告与通知](BACKEND.md#运营公告与玩家通知) · [公告包](../../server/platform/services/liveops/announcements) · [双宿主检查](../../server/scripts/postgres_announcement_checks.py)

创建赛季时在同一事务锁住对应模式，再检查时间区间。房间成绩在原来的计分事务内按实际结束时间查询赛季。赛季查询、榜单和赛事共用的规则已经独立构建，榜单存取与赛事编排仍由平台后端持有。[榜单与赛季](LEADERBOARDS.md) · [赛事](TOURNAMENTS.md) · [赛季双宿主检查](../../server/platform/backend/competition_seasons_postgres_test.go)

## 拆分顺序与验收

1. 隔离房间维护、奖励处理和赛事结算，先以余额达上限的真实 PostgreSQL 复现验证调度公平性。
2. 隔离赛季、榜单、赛事，以及公告通知。将通用基础包归入 `core`，检查生成协议、GNS 原生桥和已有 Go 调用入口。
3. 拆分房间匹配、社区、身份、经济和 LiveOps，逐步把跨域 SQL 迁到数据所有方的入口。用真实双宿主场景验证每条原子业务。

当前目录和接口见调度文档，批次验收和进行中的能力见专项进度。[当前服务端分布](SCHEDULING.md#代码放在哪里) · [专项进度](IMPROVEMENTS.md)
