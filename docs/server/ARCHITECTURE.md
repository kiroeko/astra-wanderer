# 服务端分层与运行边界

Astra 的生产服务由平台和项目两个 Go 模块组成，共用一套 PostgreSQL。平台模块可独立构建，项目模块提供 Astra 的玩法与生产入口。`server/examples` 是单独的 Go 模块，验证其他程序如何选择平台能力。[模块装配与空库验收](MODULES.md)

| 边界 | Astra 的用法 |
| --- | --- |
| Go 包 | 一个目录下的同包 Go 文件一起编译。包可以包含多种类型和函数，只有导出的名称能被其他包使用。公告和钱包各有自己的包。 |
| Go 模块 | 一个 `go.mod` 管理一组包的导入路径和依赖。Astra 应用模块依赖平台模块。平台模块可脱离项目模块单独构建。 |
| 进程 | `cmd/astra` 构建同一个服务端程序。启动 JSON 为每个进程选择组合、匹配或房间角色。多个房间宿主可独立扩容。 |

[Go 包与项目布局](https://go.dev/doc/modules/layout) · [Go 模块定义](https://go.dev/doc/modules/gomod-ref)

## 多人服务器的参考做法

- Nakama 将一场权威对局的状态和固定频率循环交给一个宿主。匹配完成后可以创建对局，玩家随后加入指定对局。[Nakama 权威多人模式](https://heroiclabs.com/docs/nakama/concepts/multiplayer/authoritative/) · [匹配流程](https://heroiclabs.com/docs/nakama/concepts/multiplayer/matchmaker/)
- Colyseus 将每个房间归属一个具体进程。客户端先从入口拿到席位，再连接拥有该房间的进程。[Colyseus 扩容](https://docs.colyseus.io/scalability)
- GameLift 将匹配与选址、宿主就绪及游戏连接分别处理。客户端取得分配结果后直接连接游戏宿主。选址可以按照宿主容量和延迟作决定。[GameLift 宿主与会话分配](https://docs.aws.amazon.com/gameliftservers/latest/developerguide/gamelift-howitworks.html)
- Riot 为权威步进设置比 tick 间隔更严格的运行预算。剩余时间留给长尾、系统调度和其他工作。Astra 按实际频率和房间密度测量自己的预算。[Riot 服务端帧预算](https://playvalorant.com/en-gb/news/dev/how-we-got-to-the-best-performing-valorant-servers-since-launch/)

据此，Astra 的一间实时房在任一时刻只有一个权威。输入、C++ 模拟、AOI 和快照发送都留在该宿主。匹配、发席位、跨房交接和运营控制可以使用现有跨宿主调用。普通 tick 使用房内已取得的数据。必须早于公开结果提交的持久意图使用有期限的提交路径，后续奖励交付由后台独立处理。[当前房间和同步边界](SCHEDULING.md) · [房间准入](ROOM_PLUGINS.md)

## 联机实现范围

Astra 以 PvE 协作为主，PvP 属于次要玩法。联机优先保障操作响应、合作战斗的权威结算，以及掉线和过图后继续游玩。PvP 沿用同一套房间权威和有界命中补偿，竞技级公平性属于次要目标。

**整世界回滚明确排除在服务端实现范围之外。** 这里的「整世界」指迟到输入可能影响的整份权威模拟状态，范围可以是一场战斗或一个房间。举例说，服务器在第 120 tick 收到一条应于第 114 tick 生效的闪避输入。整世界回滚会把受影响的状态恢复到第 114 tick 之前，将闪避和其他玩家、怪物在这段时间的输入一起重算到第 120 tick。原先算出的命中、扣血、硬直和死亡都可能改写。Astra 的运行中房间按当前权威 tick 推进。个人进度和已提交奖励按各自的事务与收据处理。

以下能力属于联机实现范围之外。

| 范围外项目 | Astra 的运行边界 |
| --- | --- |
| P2P 联机 | 房间权威由服务端进程持有，包含本地和局域网试玩。玩家客户端之间的联机与由玩家客户端承接权威都在范围之外。 |
| 实时游戏流量中继 | 包由原生客户端通过 GNS UDP 发往权威房间宿主。独立转包服务也在范围之外，转发数据包与裁决游戏状态是两个独立职责。 |
| 浏览器实时房间传输 | 玩家使用原生客户端。面向浏览器的 WebSocket、WebTransport 或 WebRTC 实时入房网关属于范围外项目。React 运营台通过 HTTPS 使用运营接口。 |
| 服务端内置 JavaScript 和 Lua 运行时 | 服务端扩展由 Go 在构建时接入已有接口，共享玩法模拟使用 C++。Nakama 式的 JS/Lua 插件宿主属于范围外项目。 |

- 客户端预测和重演只修正本机预测状态及表现。远端角色按已收到的权威样本插值。
- 服务端命中回溯在有限窗口内读取攻击者当时看到的目标位置，当前 tick 裁决并提交结果。
- 已启用的单房检查点用于宿主故障接管。另行保存的房间录像在独立模拟实例中重放，用于诊断和校验。

[命中回溯与客户端预测](../network/PROTOCOL.md#命中回溯) · [单房检查点与离线重放](REPLAY.md)

### 三维开放世界的移动归属

三维开放世界以客户端解算的普通移动为准。Godot 负责脚下支撑、山壁、桥板和飞行时的地形接触。大部分移动只影响行走体验。房间使用客户端上报且通过逻辑校验的位置更新 AOI、其他玩家看到的位置和玩法裁决。

能绕过玩法前置条件或产生收益的通行，由服务端用具名的逻辑体积或玩法条件把关。上锁宝库的保护范围覆盖整个受保护区域，包含可绕过门口的侧面和上方入口。进入时检查路径和准入资格，开箱时仍检查前置条件、交互位置、领取权和回执。某块桥板是否挡住招式，由该玩法的命中规则决定。承担遮挡规则的表面可以在作者数据里声明对应的逻辑体积。

普通地形的异常移动走行为埋点。核查时看相邻坐标和时间差，并结合传送、过图和重连标记解释速度或跳点。服务端当步据以裁决的是逻辑体积、当前玩法条件和本次认可的位置。 [云桥接线](../network/SPATIAL_WORLD.md#移动与玩法裁决) · [客户端埋点上报](PLATFORM_EVENTS.md#客户端延后上报)

## 核心层已落地

`server/platform/core` 包含十个生产 Go 包。下表以 Windows 生产构建列出标准库以外的直接依赖。手写 Go 代码行用 cloc 2.08 统计，省略测试、生成代码与 C++ 原生桥。

| 包 | 手写 Go 代码行 | 直接依赖 |
| --- | ---: | --- |
| `gns` | 242 | `core/nativeabi`、`core/netcode`。原生桥依赖 GameNetworkingSockets |
| `hostlifecycle` | 56 | Go 标准库 |
| `hoststats` | 421 | Go 标准库 |
| `jsondoc` | 84 | JSON Schema v6 |
| `keys` | 52 | Go 标准库 |
| `livebus` | 126 | `go-redis/v9` |
| `nativeabi` | 39 | Go 标准库。Linux 通过 cgo 调用动态加载器 |
| `netcode` | 7,126 | `core/wire`、Protobuf |
| `outbox` | 426 | bbolt |
| `wire` | 0 | Protobuf，Go 代码由 v1 协议生成 |
| 合计 | 8,572 | |

可用 `go -C server/platform build ./core/... ./services/...` 单独构建核心层与通用服务。依赖检查也会读取当前系统未编译的 Go 文件。用例依赖所需的领域能力，HTTP 入口依赖用例。完整装配层可以接入这些包并提供主服的授权、运行钩子和观测。[包依赖检查](../../server/platform/core/architecture_test.go) · [原生装配入口](../../server/bridge/CMakeLists.txt)

从 `server/platform/core/gns/bridge` 可构建独立传输库，从 `server/bridge` 可构建 Windows 与 Linux 的 GNS 和模拟组合桥。两个平台共享 Go 房间逻辑、C++ 规则和 v1 ABI，各自使用系统的动态库调用。Linux 的正式房间与匹配进程已用真实 PostgreSQL、Redis 和证书认证的 UDP 客户端验证入房、双人快照与停机。[原生联机测试](../../server/game/native/backend_udp_test.go) · [构建](README.md#linux-构建)

## 目标代码目录

```text
server/
  go.mod
  platform/
    go.mod
    core/
      netcode/ gns/ wire/ keys/ jsondoc/ nativeabi/
      hostlifecycle/ hoststats/ outbox/ livebus/
    services/
      rooms/ identity/ community/
      competition/ economy/ liveops/ realtime/ worlds/
    application/  # 可独立调用的应用用例与跨域事务
    httpapi/      # 可独立挂载的 HTTP 入口
    schema/       # 安装与校验程序所选的 v1 建表定义
    backend/      # 完整 API 装配与宿主运行时适配
  game/
    catalog/ combat/ exploration/ farm/ native/
  cmd/astra/
  examples/       # 可单独构建的接入示例
```

| 责任 | 数据与边界 |
| --- | --- |
| `platform/core` | 权威循环、连接与传输、宿主控制、可靠投递机制。处理 Actor、tick、载荷和交付承诺。 |
| `platform/services` | 平台领域模块层，负责领域规则、SQL 和 v1 建表定义。账号、房间目录、世界存档、成绩、钱包和账本各自有明确的写入入口。 |
| `platform/application`、`platform/httpapi` | 应用层协调权限、领域锁、事务与组合回执。HTTP 适配层接收请求并映射结果。 |
| `platform/schema` | 按调用方声明的顺序安装 v1 组件，在一个事务写入建表结果和安装记录。组件各自维护建表定义。 |
| `platform/backend` | 完整平台 API 与宿主运行时的装配，接入统一的鉴权、限时、操作钩子、房间活动检查和后台任务。 |
| `server/game` | Astra 的创角模板、状态格式、技能与掉落规则、房间内容和游戏表。自行选择使用哪些平台能力。 |
| `cmd/astra` | 从启动 JSON 装配共享依赖、平台服务与游戏目录，选择节点角色，管理运行与关闭。 |

农场、远征和独立对战示例通过同一个世界契约接入房间引擎。竞速服独立装配账号会话、运营审计和分数榜。对战服选择生产房间目录、持久席位和匹配，从空库验证真实 GNS 开房、入房、对战、重连和关房。它和 Astra 共用各组件的 v1 建表定义。[世界契约](../../server/platform/core/netcode/world.go) · [模块装配与验收](MODULES.md)

## 玩法与房间适配

`server/game` 主包直接使用 `identity.Identity`、`characters.Profile` 和 `characters.Template`。生产 `go list -deps ./game` 由回归检查，构建依赖中不能出现 `platform/backend`。`game/catalog` 生成宿主的模式声明，`cmd/astra` 装配权限、RPC 和指标。[玩法接口](../../server/game/service.go) · [编译依赖检查](../../server/game/dependency_test.go)

探索读取房间标识、模式、世界和权威角色样本。Astra 适配器为同一个调用者和席位保留校验能力，拾取与采集在各自事务里调用它锁定角色、复核房间和席位。农场和机关通过授权的世界修改入口提交变动。传送交给同一房间权威执行，并在最终角色帧运行玩法校验。[Astra 适配器](../../server/cmd/astra/gameplay_rooms.go) · [房间写入授权](../../server/platform/backend/world_mutation.go)

## 领域写入口与事务

普通命令由领域模块持有事务。发放和消耗负责锁定活跃账号与角色，并一起提交余额、库存及账本。记分负责窗口、次数、排名和请求回执。存档槽负责按修订条件写入，聊天和实时流负责有序写入与订阅版本。授权入口由调用方装配。[资产命令](../../server/platform/services/economy/assets/writer.go) · [榜单命令](../../server/platform/services/competition/scoreboards/mutations.go) · [存档槽](../../server/platform/services/storage/save_slots.go) · [聊天发布](../../server/platform/services/community/chat/publish.go) · [实时流发布](../../server/platform/services/realtime/streams/publish.go)

跨域用例拥有整个 PostgreSQL 事务，并按固定次序取得领域写入口。角色资产写入口只操作它锁定的角色，榜单写入口绑定具体榜单实例，对象写入口只能写已取得集合锁的目标。对象内容在进入写事务前按集合规则验证。游戏通过命令提交完整变更，底层余额更新、库存增减、账本记录与索引维护由各领域内部完成。[资产写入口](../../server/platform/services/economy/assets/writer.go) · [对象写入口](../../server/platform/services/storage/batches.go) · [SQL 写入归属检查](../../server/platform/core/ownership_test.go)

账号为自己的角色写资产时，可在事务内用 `LockOwnedActiveCharacterTx` 校验归属和活跃状态，再取得角色锁。房内领取由房间权威复核会话和席位；延迟战果由持久结果及其收件人规则授权。这些用例完成各自的校验和上游加锁后，可用 `LockCharacterTx` 或 `LockCharactersTx` 锁定资产写入的角色。创建新报价或接受交易时，交易用例先锁双方账号，再锁角色与报价，并在写入前确认双方均未进入删除流程。[资产写入口](../../server/platform/services/economy/assets/writer.go) · [在线房间授权](../../server/platform/backend/member_room.go) · [交易回归](../../server/platform/backend/assembly_trade_postgres_test.go)

| 用例 | 事务与重试约定 |
| --- | --- |
| 农场收获与探索拾取 | 玩法先取得房间授权和角色锁。在同一事务写入地块或领取状态、玩法回执及奖励。农场用同一请求键重试，拾取用同一掉落 ID 重试。提交过的奖励只发一次。[农场回归](../../server/game/action_receipts_postgres_test.go) · [拾取回归](../../server/game/exploration_loot_instance_postgres_test.go) |
| 角色榜单结算 | 先锁榜单，再锁账号和角色，记分时锁参赛者。将奖励内容写入记分回执的指纹，成绩、资产和两个回执一起提交。[结算用例](../../server/platform/application/scoreboards/settlement.go) · [失败回滚与重试](../../server/platform/backend/scoreboard_standalone_postgres_test.go) |
| 房间胜场与赛事派彩 | 房间战果先登记持久意图，交付锁定结果和适用赛事后提交成绩、资产与回执。赛事关账和派彩义务共同提交，后续派奖与完成标记在同一个交付事务。[交付用例](../../server/platform/application/settlement/) · [持久队列](../../server/platform/services/rooms/results/reward_queue.go) |
| 删号 | 先清退运行时资源，按匹配、赛事、账号、角色的次序加锁。资产模块一次清理余额、库存和历史，房间结果模块清理领取记录。独立装配只接已安装的模块清理。[删号用例](../../server/platform/application/accountretirement/retirement.go) |
| 账户恢复与多对象更新 | 先锁集合范围，再取使用到的活动门、账号、角色或对象锁。恢复的存档、资产和审计与回执共同提交。批量更新用标准化请求指纹核对重试，删除账号后仍保留其他玩家的回执内容。[账户恢复](../../server/platform/application/accountrestore/) · [多对象更新](../../server/platform/application/multiupdate/update.go) |

持久战果由结算入口校验权威并锁世界，玩法回调负责写结果，房间目录在原事务推进恢复边界和有序回执。[结算入口](../../server/platform/services/rooms/directory/result_authority.go)

### 持久数据的写入归属

| 数据 | 所有方 | 调用方职责 |
| --- | --- | --- |
| 好友、申请与拉黑 | `services/community/relationships`，包含列表、分页、私有备注和账号清理 | 按账号顺序加锁，在同一事务提交收件箱、聊天和在线状态的影响。 |
| 订阅协议、付款与权益 | `services/economy/subscriptions`，包含回执、状态推进、刷新和渠道对账 | 调用渠道验单与查询，装配玩家授权、运营审计和后台任务。 |
| 角色实例、存档与版本 | `services/identity/characters`，包含创建、实例查询、修订写入、导入和删除 | 在事务中读取角色，计算成长和拾取的存档变更，再提交角色存档与游戏回执。 |
| 库存、钱包和账本 | `services/economy/assets` | 用 `CreditReward` 发放货币和道具，由资产模块共同提交持有量和账本。组合操作先取得事务绑定的资产写入口，交易双方通过 `ExchangeWith` 同时转移货物和价款。 |
| 渠道订单、冲正与退款请求 | `services/economy/commerce` | 用 `LockOrderTx` 按渠道和订单号序列化履约与冲正。应用层验单、选择商品并核对账号归属。履约命令用订单自身的事务取得资产写入口并完成发货。运营冲正用例在同一事务提交扣回、状态和审计。 |
| 通用榜单及记分回执 | `services/competition/scoreboards` | 受信玩法提交成绩。运营用例通过权限和审计事务管理榜单。 |
| 游戏访问撤销 | `services/identity/gameaccess`、`services/rooms/admission` | 各自撤销会话、供应商授权或私人访客，并在同一事务登记宿主可消费的变更游标。 |
| 实时发布 | `services/community/chat`、`services/realtime/streams` | 聊天在分配消息 ID 前锁频道。实时流锁定流并分配序号、写入消息后推进订阅版本。各自的发布入口负责同一事务内的顺序。 |
| 世界存档 `world_states` | `services/worlds`，包含创建、读取校验、修订写入及按所有者清理 | 调用方校验在线成员、可结算的房间代次或账号生命周期权限，并在同一事务提交玩法回执、奖励和存档。 |
| 房间目录、宿主租约与恢复检查点 | `services/rooms/directory`，包含检查点归属、恢复接管、发布和结果保留 | 准入包调用目录入口完成席位变更所需的检查点更新。宿主装配运行时，按恢复流程校验并发布。 |
| 匹配票据、票据成员与队列位置 | `services/rooms/matchmaking`，包含确认、重新排队、组队变更和账号清退的票据规则 | 账号与队伍流程在现有事务和锁顺序内调用匹配入口，再处理本领域的数据及通知。 |

账号导出在同一份 PostgreSQL 快照中读取各领域允许导出的字段，共用行数和字节预算。账号删除在同一事务中调用数据所有方的清理方法。依赖检查覆盖 Go 包方向，写入检查约束已收拢的表，避免业务或 HTTP 处理器再次直接写入这些数据。[账号导出](../../server/platform/backend/account_export.go) · [依赖方向](../../server/platform/core/architecture_test.go) · [写入归属检查](../../server/platform/core/ownership_test.go)

世界存档使用 v1 JSON 对象。存储入口校验写入大小和 PostgreSQL JSONB 的实际大小，以读取时的修订号为前提递增一次。事务失败时，玩法回执、资产和存档一起回滚。玩法负责解释机关、农田和关键遭遇字段。提交后房间接收新修订，新宿主发布房间前重新核对当前存档。[世界存储](../../server/platform/services/worlds/repository.go) · [在线世界变更](../../server/platform/backend/world_mutation.go) · [世界发布](../../server/platform/backend/world_store.go)

### 世界存档的跨域事务

| 操作 | 事务发起方与授权 | 关键锁顺序 | 提交与重试 |
| --- | --- | --- | --- |
| 在线公共存档，例如农场 | 房间服务确认本地连接、房间权威、当前账号代次、有效游戏会话和公共席位。同账号的合法登录可以操作未绑定特定登录的公共席位。 | 房间 → 账号 → 会话 → 角色 → 集群席位 → 世界。收获沿用已锁定的角色写余额和账本。 | 世界修订、玩法回执、物品和账本一起提交。相同请求键与内容取回原回执。 |
| 公共房角色写入，例如拾取 | 房间服务在资产事务中复核当前账号代次、有效登录和公共席位。 | 房间 → 账号 → 会话 → 角色 → 集群席位。 | 会话撤销一经提交，持有旧席位的请求立即失去写权限。[撤销回归](../../server/platform/backend/world_mutation_postgres_test.go) |
| 在线个人世界编辑 | 房间服务确认本地连接、房间权威和有效游戏会话，再校验当前个人访问及编辑权。 | 房间 → 账号 → 会话 → 世界 → 个人成员记录。 | 机关状态与回执一起提交。同键重试仍检查成员和编辑权限。 |
| 个人房角色写入 | 房间服务校验当前房间、登录和访客成员资格后加锁角色。 | 房间 → 账号 → 会话 → 世界 → 个人成员记录 → 角色。 | 拾取、采集等规则在玩法事务内提交资产和回执。 |
| 需要房间权威证明的远征结算 | 投递进程校验当前宿主代次，或校验退役记录允许提交的房间、epoch 和 tick。 | 活跃来源按宿主 → 房间 → 世界加锁。退役来源在世界锁下读取退役记录。每批按角色 ID 顺序锁定未进入账号删除流程的掉落收件者。 | 遭遇完成收据、世界投影、掉落与有序结果回执一起提交。一次锁等待超过 250 ms 会中止本次事务，由持久日志重试。同一结果沿用原编号。 |
| 账号清理 | 清理 worker 认领持久删除请求，先释放房间权威和席位，再开启清理事务。 | 锁定删除请求和匹配活动，按既有顺序锁定相关赛事、待删账号、所属角色。访客农地按世界 ID 加锁后修订，所属世界按账号清理。 | 平台和玩法清理、删除完成回执一起提交。失败后请求仍待处理，可在认领期限后由其他节点继续。 |

新增同时变更世界和资产的操作时，由操作的协调方开启事务并校验授权，再调用各数据所有方。同键同参取原回执，同键异参返回冲突。农场和机关的作用域是世界与角色，分别核对动作与地块、地图与机关。成长的作用域是账号，核对操作、发起角色和参数。验收在已写回执或资产后令最后一项写入失败，核对修订、余额和回执回滚，并用原键重试一次。角色、资产与世界的变更走各自的所有者入口。[在线授权与提交](../../server/platform/backend/world_mutation.go) · [战果投递](../../server/game/expedition_settlement.go) · [农场与机关回归](../../server/game/action_receipts_postgres_test.go) · [成长回归](../../server/game/growth_postgres_test.go)

渠道订单的锁顺序为订单、账号、角色资产。发货重试对照原回执的角色、金额、币种、产品和商户归属，先到的退款或拒付会阻止迟到的付款凭据触发发货。人工冲正的资产扣回、状态与审计一起提交。SQL 写入归属检查覆盖履约、冲正、先到退款、退款请求和商户绑定；运营详情仍可联表查询。[订单写入口](../../server/platform/services/economy/commerce/orders.go) · [渠道结算应用](../../server/platform/application/commerce/reconciliation.go) · [写入归属检查](../../server/platform/core/ownership_test.go)

数据库提交后，在线写入将完整修订交给房间，模拟在后续 tick 生效。维护 worker 每 2 秒为有连接的持久房间补读 PostgreSQL，每轮有 1 秒的执行预算。房间只应用较新的修订，数据库读取在房间 tick 之外。房间发布前也会复核存档，以读到建房期间刚提交的结算。[投影与补读](../../server/platform/backend/world_store.go) · [延迟和读量测量](LOAD_PROFILE.md#世界存档投影)

拆包时记录每个包的手写生产代码量、直接依赖、路由与数据所有者、后台任务和应用层协作入口。包的规模与需要一起变更的职责对应。可以一起验收的路由、规则、存取和任务随同一领域移动。使用 Go 的导出边界和依赖图验证核心可独立构建，以及平台源码独立于 Astra。项目维持当前唯一的 v1 协议和初始数据库结构。

## 运行与扩展

单进程装配是指一次启动可以在同一个 Go 进程中接入 HTTP、匹配、房间循环和后台任务。日常试玩可以使用一个 `combined` 节点。部署时可运行多个同一程序的实例，各自按配置使用 `combined`、`matchmaker` 或 `room`。房间内动作保持直接的 GNS 数据路径，一个房间在任一时刻只有一个权威宿主。账号、会话、订单和资产使用共同的 PostgreSQL 事务规则。集群可启用检查点接管，符合发布指纹的新宿主可从检查点恢复。AOI 在宿主内部决定哪些对象发给谁，世界交接由权威切换流程处理。[宿主角色与两机配置](CONFIGURATION.md#两台机器都运行房间) · [跨宿主接管设计](REPLAY.md#跨宿主接管设计) · [开放世界 AOI](../network/OPEN_WORLD_AOI.md)

普通入房、离房、重连和过图对涉及的角色按 ID 顺序加锁，数据库席位约束负责跨宿主唯一性。定期保存和清理沿用逐角色入口。房间目录在运行时准备好之后发布，发布应答不明时按房间 ID 和宿主代次确认结果。父房间和子房间按同一关房规则退役，子房间有玩家时，房主或运营主动关闭父房间会收到冲突。

```mermaid
flowchart LR
  Player[游戏客户端] -->|登录、匹配、取席位| Match[匹配节点]
  Match -->|建房、预留席位| Room[房间宿主]
  Player <-->|GNS 输入和快照| Room
  Match -->|目录和队列| DB[(共享 PostgreSQL)]
  Room -->|对局结果和持久事件| DB
```

判断模块是否需要独立部署时，看它是否需要独立扩容、故障隔离或发布时间。房间和匹配已有可直接部署的进程角色。好友、公告和赛事保留同进程的 Go 调用和 PostgreSQL 事务。后台任务分别管理超时与并发量，验证一条持久写入卡住时，其他任务和权威房间仍能推进。后续根据 tick 耗时、队列等待和连接池压力分别扩容，优先增加房间宿主并调整选址。

## 已迁移的领域包

| Go 包 | 手写生产代码 | 直接依赖 | 路由、数据与任务 |
| --- | ---: | --- | --- |
| `services/liveops/announcements` | 191 行（cloc） | Go 标准库 | 负责公告文本规则、分页读取、幂等发布、定向公告清理和每批 128 人的持久投递。平台 HTTP 层装配运营授权与脱敏审计。面向玩家的收件箱仍使用现有通知表。 |
| `services/liveops/configs` | 818 行（cloc） | Go 标准库、`core/keys`、`core/jsondoc`、JSON Schema v6 | 持有配置契约、发布与重置收据、分群规则、运行设置持久化和定时生效记录。HTTP 授权、审计和跨宿主唤醒由后端装配。[配置发布](CONFIGURATION.md#玩法配置发布) |
| `services/competition/seasons` | 152 行（cloc） | Go 标准库、`schema` | 持有赛季定义、同模式重叠校验、赛季查询及模式胜场和赛季胜场的写入规则。 |
| `services/competition/scoring` | 78 行（cloc） | Go 标准库 | 通用分数榜和赛事共用主分、次分的排序规则、更新和整数边界。 |
| `services/competition/schedule` | 48 行（cloc） | Go 标准库、gronx | 通用分数榜和周期赛事共用 UTC 时间桶、Cron 校验与时间边界计算。 |
| `services/competition/scoreboards` | 1,324 行（cloc） | Go 标准库、`core/keys`、`schema`、竞赛计分和日历包 | 持有独立比分榜的参赛者、定义、成绩、收据、排名读取、窗口重置和公开成绩修正。HTTP 授权、运营审计和玩法编排由调用方装配。 |
| `services/competition/tournaments` | 1,816 行（cloc） | Go 标准库、`core/keys`、`schema`、计分、日历和资产服务 | 持有赛事定义、周期、取消和结算状态、参赛次数、成绩和回执、公开与运营榜单、历史更正及派彩完成标记。[赛事](TOURNAMENTS.md) |
| `services/economy/assets` | 973 行（cloc） | Go 标准库、`core/keys`、`core/jsondoc`、`persistence/postgres`、`schema` | 持有钱包、库存、账本、资产恢复与清理、运营发放和对账。普通资产命令管理事务，组合写入口绑定已锁定的角色与事务。 |
| `services/identity` | 976 行（cloc） | Go 标准库、`core/keys`、`persistence/postgres`、`schema`、`services/identity/credentials` | 持有账号资料、登录、会话签发与轮换、密码凭据流程及邮箱验证。HTTP 限流、SMTP、运营授权、审计与宿主实时连接处置由上层装配。 |
| `services/identity/characters` | 344 行（cloc） | `core/keys`、`core/netcode`、`persistence/postgres`、`schema`、`services/identity` | 持有角色档案、模板描述及存档格式。锁定角色、普通修订写入、按宿主权威修订写入、导入与删除从这里进入。 |
| `services/identity/credentials` | 73 行（cloc） | `x/crypto/argon2` | 密码记录、并发派生预算、访问令牌与一次性口令。 |
| `services/identity/staff` | 649 行（cloc） | Go 标准库、`core/keys`、`services/identity`、`services/identity/credentials` | 持有运营角色上限、权限目录与有效授权、模板修订及分派、运营成员撤权、邀请签发与兑换。后端在共享事务中组合审计、存储集合授权和游戏会话影响。[运营权限](OPERATOR_ACCESS.md) |
| `services/rooms/admission` | 615 行（cloc） | Go 标准库、`core/netcode`、`schema`、`services/rooms/directory` | 持有单模式急停、模式事务锁、整组占位、席位释放和转移、登录代次校验与重连定位。后端协调原生运行时席位和检查点恢复。[单模式准入急停](CONFIGURATION.md#单模式准入急停) |
| `services/rooms/directory` | 2,068 行（cloc） | `core/keys`、`core/netcode`、`core/redisclient`、`golang.org/x/text` | 持有目录与租约、持久房间发布、检查点恢复、转移时的权威锁和结果保留。上层协调实时房间实例和跨域授权。 |
| `services/rooms/matchmaking` | 856 行（cloc） | Go 标准库、`services/rooms/admission` | 持有持久票据、队列游标、投票确认、分房重试、席位回执和实时修订。调度、玩法策略、队伍与账号的复合写入，以及实际房间和席位分配由后端装配。[匹配](MATCHMAKING.md) |
| `services/community/relationships` | 464 行（cloc） | `core/jsondoc`、`core/keys`、`services/identity` | 持有好友、申请、拉黑、备注的读写和导出。上层按固定顺序锁定账号，在同一事务提交收件箱变更或聊天、在线状态唤醒。 |
| `services/economy/subscriptions` | 644 行（cloc） | `core/keys`、`services/identity` | 持有订阅协议、付款事件、权益、对账及刷新调度。渠道调用和运营授权由上层装配。 |
| `services/community/guilds` | 1,626 行（cloc） | Go 标准库、`core/keys`、`services/identity`、`services/community/relationships` | 持有公会、成员角色、目录与名册、邀请、申请和禁入。运营和账号删除可在自己的事务内调用公会变更。HTTP 装配授权、审计、收件箱和聊天唤醒。 |
| `services/community/inbox` | 613 行（cloc） | Go 标准库、`core/keys`、`schema`、`services/identity`、`services/realtime/topics` | 持有持久收件箱、批次去重回执、已读及软删除、批量修正和账号清理。写入与主题修订同事务提交。运营授权、审计与实时连接生命周期由后端装配。[持久通知](BACKEND.md#批量业务通知与在线投递) |

发布在授权事务中调用公告包，只有第一次写入才同时登记审计。投递在同一事务追加玩家通知、提交实时唤醒修订并保存游标。后台任务在调用方保持自己的超时与轮询节奏。双宿主 PostgreSQL 与 Redis 验证了定向和全服投递、续页、幂等、软删除与实时唤醒。[公告与通知](BACKEND.md#运营公告与玩家通知) · [公告包](../../server/platform/services/liveops/announcements) · [双宿主检查](../../server/scripts/postgres_announcement_checks.py)

创建赛季时在同一事务锁住对应模式，再检查时间区间。房间成绩在计分事务内按实际结束时间查询赛季。独立比分榜共享榜行锁、窗口和收据规则。房间结果、模式胜场、赛事入分和奖励由应用结算用例协调提交。[榜单与赛季](LEADERBOARDS.md) · [赛事](TOURNAMENTS.md) · [赛季双宿主检查](../../server/platform/backend/competition_seasons_postgres_test.go)

`platform/backend` 仍承载应用装配及逐步迁出的领域实现。按数据所有权与事务边界移动能独立验证的领域，同类规则的查询和写入随同一领域维护。[交付与剩余范围](IMPROVEMENTS.md)

## 拆分顺序与验收

1. 隔离房间维护、奖励处理和赛事结算，先以余额达上限的真实 PostgreSQL 复现验证调度公平性。
2. 隔离赛季、榜单、赛事，以及公告通知。将通用基础包归入 `core`，检查生成协议、GNS 原生桥和已有 Go 调用入口。
3. 拆分房间匹配、社区、身份、经济和 LiveOps，逐步把跨域 SQL 迁到数据所有方的入口。用真实双宿主场景验证每条原子业务。

当前目录和接口见调度文档，批次验收和进行中的能力见专项进度。[当前服务端分布](SCHEDULING.md#代码放在哪里) · [专项进度](IMPROVEMENTS.md)
