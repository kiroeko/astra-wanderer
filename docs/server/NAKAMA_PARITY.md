# Nakama 开源服务端能力盘点

按具体 RPC、消息或 Go 扩展方法查阅时，可直接进入[玩家与实时](parity/NAKAMA_PLAYER.md)、[运营](parity/NAKAMA_CONSOLE.md)及 [Go 扩展](parity/NAKAMA_RUNTIME.md)明细。

比较本地 Nakama `e33f5e72c6fe82c45dc62a7a7bcee28a6647378e` 和 Astra `8f53e30`。本页固定审计起点，以便区分原有能力与本次交付。覆盖 Nakama `server/` 的 **132 个非测试 Go 文件**，交叉检查 **90 个玩家 API RPC**、**94 个控制台 RPC** 和 **50 个实时消息变体**。响应也属于消息变体，上述数字不能相加换算成功能数。后续交付以[能力总表](CAPABILITIES.md)和各项验收为准。[对照源码树][ns] · [玩家协议][api] · [运营协议][console] · [实时协议][rt]

表中只列差异。“部分”说明已存在的同名系统仍欠缺哪些语义，“缺”表示在当前宿主、API 或协议中未找到，“可选”取决于产品或渠道。“项目专项”按 Astra 的需求独立验收。最右一列是达到目标的判据，本页的静态核对不会自动将它标记为已通过。

## 房间、连接与消息分发

| 能力 | 状态 | Astra 语义与缺口 | 验收判据 |
| --- | --- | --- | --- |
| 加入、离开和终止回调 | 部分 | 房间管理、角色进出和失租退房已有。可单独登记的玩法准入拒绝、终止宽限、生命周期观察要分别核对。 | 两种模式可对相同入房请求做不同决定，停服给获准房间收尾机会。 |
| 外部逐条信号与答复 | 缺 | OfferWorldState 注入可覆盖的完整状态。缺 Nakama MatchSignal 对应的受信请求、串行处理、回执和超时。 | 满队列、超时、房间关闭各有结果，改变权威状态的输入可重放。 |
| 在线查询运行中的玩法状态 | 部分 | 可查房间成员、指标，也可离线回放。缺可由模式注册、有限时和大小的只读诊断请求。 | 授权查询命中房间拥有者，隔离慢查询。 |
| 大厅与房间查询 | 部分 | 支持跨宿主列表、空位、已声明标签相等、固定排序与分页。缺多条件标签表达式与可复用索引。 | 千房目录中分页稳定，未列出房不可被条件搜索泄漏。 |
| 入站容量与公平 | 部分 | 起点已有宿主每轮事件数、包大小、房间和每席收件箱。缺解码前每连接的消息数与字节预算。Nakama 的包长、队列、读写期限是参考点，双预算是 Astra 的调度要求。 | 噪声连接打满其预算时，正常连接仍推进，指标能区分消息和字节压力。 |
| 会话索引、任意 stream 和按成员发消息 | 部分 | 房间成员、AOI、账号在线和固定 SSE 主题独立维护。缺通用 session↔stream 索引、按 stream 列成员、定向发送、断开批量离订。 | 断开自动清理全部订阅，私密成员不可枚举，重复加入不生成重复在线事件。 |
| 关注在线状态 | 缺 | 有心跳和好友在线读取，缺 RT StatusFollow/Unfollow、状态文本和订阅者增量。 | 关注获得基线，取消后停止收到变化，拉黑立即撤销可见性。 |
| 转发型房间、WebSocket JSON 与玩家 gRPC | 可选 | Nakama 有非权威中继和 WS JSON/protobuf。Astra 的 PC 目标采用 GNS 权威战斗、HTTP 控制面。 | 若需额外传输，独立验证准入、包长、弱网和序列化一致性。 |
| 客户端预测、回滚、回溯、AOI | 项目专项 | Astra 另有 C++ 共享模拟、预测重放、远端插值、命中回溯和九宫格。Nakama 权威房间本身只调度游戏提供的规则。 | 弱网迟到命中、移动纠偏、跨区/热点在真实客户端可复测。 |
| 跨宿主接续同一战斗帧 | 项目专项 | 角色存档、持久农场和个人奖励意图可恢复。整套 NPC AI、技能阶段、Buff 和输入确认仍缺跨宿主恢复。 | 出招途中强杀原宿主，逐项比较新宿主模拟和资产。 |

Nakama 的 `LocalStreamManager.UserJoin` 验证 session 所属节点，`LocalMatchRegistry` 管理当地权威房。不能用这两个开源实现推断参考库能透明跨宿主续战。[Nakama 房间循环][match] · [房间索引与 Signal][registry] · [成员索引][tracker] · [StreamManager][stream] · [分发][router] · [Astra 房间](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/netcode/room.go) · [控制入口](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/netcode/room_control.go) · [实时宿主](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/netcode/server.go) · [大厅查询](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/room_search.go) · [固定订阅](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/live.go) · [弱网实测](../network/QUALITY.md)

## 匹配、实例和玩法扩展

| 能力 | 状态 | Astra 语义与缺口 | 验收判据 |
| --- | --- | --- | --- |
| 候选检索、可插拔算法与排队统计 | 部分 | 同库一把匹配锁，每轮最多 1,024 张候选票。缺索引候选表达式、人数倍数、自定义处理器、每种队列的等待统计。 | 不同模式可并行推进，超大候选集不饿死旧票，给出等待 p95 和取消延迟。 |
| 增减服务器实例 | 缺 | Astra 可选已有宿主。Nakama Fleet Manager 提供可插拔接口及创建回调，资源供应由提供方完成。 | 无容量时只申请一次，重复/迟到回调安全，失败和释放可观测。 |
| 模式注册、命名业务 RPC 和 HTTP 扩展 | 部分 | 已有编译期 Go Mode、World 和 C++ 适配。缺按名 RPC、注册表、标准调用上下文、授权及大小限制。 | 两模式独立注册，重复名启动失败，超时和越权可测。 |
| API、实时、会话和关服钩子 | 部分 | 房间事件有 Commit/Observe。缺覆盖玩家 API 前后、实时消息前后、会话起止、排行榜重置和停机的公共扩展点。 | 明确定义回调顺序、取消与错误，记录耗时并保护房间。 |
| 非关键异步事件与持久投递 | 部分 | 本地 outbox 有持久接收、合批、恢复与幂等处理。缺面向临时遥测/通知的有界工人池和丢弃计数。Nakama RuntimeEventQueue 是内存队列。 | 慢分析回调不阻塞模拟，队列过载能区分丢弃和需重试的事件。 |
| Go 插件、Lua/JS、模块工具 | 可选 | Nakama 有语言运行时、上下文、日志、本地缓存和模块注册。Astra 当前在构建时链接 Go/C++。这些包装只计一次底层能力。 | 有独立加载模块的产品需求后，再验上下文隔离、资源和故障界限。 |
| 发行宿主与部署 | 部分 | Astra 有 Windows x64 正式宿主、打包和排空。无已验收的 Linux 发行宿主及容器链路。 | Linux 产物通过 GNS、PostgreSQL、双客户端与终止信号收尾验收。 |

[Nakama 候选索引][mm] · [Go 扩展注册][go-runtime] · [事件工作池][events] · [舰队回调][fleet] · [Astra 匹配规则](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/matchmaker.go) · [匹配锁与恢复](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/match_store.go) · [节点目录](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/room_directory.go) · [宿主装配](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/cmd/astra/main_windows.go) · [持久交付](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/internal/outbox/journal.go)

## 数据、资产和经济交易

| 能力 | 状态 | Astra 语义与缺口 | 验收判据 |
| --- | --- | --- | --- |
| 对象批读和原子批写/删除 | 缺 | 在起点版本，PutStorageObject 自开事务，每次 HTTP 请求只更改一个对象。 | 第二项条件失败整批行及索引回滚，校验权限、重复键与并发。 |
| 账户、对象、钱包组合事务 | 已有 | 受信 Go `MultiUpdate` 组合账号资料、条件写删存档、索引及具名钱包增量。 | 真实 PostgreSQL 已验证余额不足、对象修订冲突、跨宿主重试和共享收据清理。[验收](../../server/platform/backend/multi_update_postgres_test.go) |
| 对象级权限与服务端对象 | 部分 | 按集合设公开读和客户端可写，按账号标识所有者。缺逐对象权限与系统全局对象的统一模型。 | 同集合的两个对象可有不同 ACL，全局对象仅特权入口改写。 |
| 搜索与索引策略 | 部分 | 已声明字符串/数值字段单条件检索和在线回填。缺多字段表达式、自定义排序、可注册的索引投影过滤。 | 多条件稳定分页，边写边回填既不遗漏也不泄漏。 |
| 多币种钱包与账本 | 部分 | 带键的余额、批量变更、运营补发及对账已验收。账本追加说明仍登记在运行时明细。 | 已验证多币种原子更新、并发扣款、幂等重试及原流水保留。[钱包协议](DATA.md#钱包与资产流水) |
| 数据库连接池、故障和备份 | 部分 | 有读写超时、有限的奖励重试、备份/恢复。起点池常量为 24 个打开/8 个空闲，缺可配置池预算及通用的提交结果不明确分类。 | 通过配置控制连接数，查到等待与占用，断连时只对安全操作重试。 |
| 多数据库与历史迁移链 | 可选 | Astra 与 Nakama 均可使用 PostgreSQL。Astra 以当前 v1 初始结构验收，Nakama 另有 CockroachDB 支持和历史迁移链。 | 当前结构能建库、备份、恢复，并以最小应用权限运行。 |

[Nakama 对象持久化][storage] · [跨资源事务][multi] · [存档搜索][index] · [钱包][wallet] · [Astra 对象](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/storage.go) · [索引](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/storage_index.go) · [数据库](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/store.go) · [资产操作](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/operations_economy.go)

## 登录、账号与社交

| 能力 | 状态 | Astra 语义与缺口 | 验收判据 |
| --- | --- | --- | --- |
| 登录限流和会话政策 | 部分 | 登录与哈希计算有并发保护。缺按账号/IP 分别计数的控制台失败锁定、可选单用户单实时连接政策。 | 分别压测同 IP 多账户、同账户多 IP 和合法重连。 |
| 用户资料和账号生命周期 | 部分 | 可查本人、用户与角色，运营可封禁。缺公开资料自助更新、单账号的完整导出/导入/删除。 | 定义删改涉及的社交、聊天、购买和审计数据，再验证授权与导出完整性。 |
| 身份提供方和绑定 | 部分 | 已有可注册的 PlatformVerifier、已绑定身份登录、解绑和 Steam。缺设备、自定义、Apple、Google、Game Center 等现成渠道。 | 对实际发行渠道验证签发者、同一身份重复绑定及最后身份解绑。 |
| 好友、屏蔽、外部导入 | 部分 | 好友申请/接受/删除、屏蔽、基础在线查询已有。缺二度好友和从外部平台合规导入好友。 | 关系去重，屏蔽优先，重复导入不重复通知。 |
| 队伍创建、成员、队长 | 部分 | 创建与邀请、接受/拒绝、准备、离开自动继任、整队匹配都有。缺主动移交、踢人、队长显式关闭及开放/隐藏检索。 | 踢人和移交并发只有一个队长，关闭后旧邀请失效。 |
| 队伍实时消息 | 部分 | 有持久队聊和组队匹配。缺自定义 PartyData、入队请求/队伍 presence 推送。 | 离队、断线、重连期间按当时成员关系发送。 |
| 公会与群权限 | 部分 | 有公开/邀请进入、会长/干部管理、移除、离开/解散与持久频道。缺成员封禁、群资料维护及更广的用户群组检索。 | 被封禁成员旧邀请也无法加入，修改资料受角色控制。 |
| 频道、历史、消息变更 | 部分 | 有私聊、队伍、房间、公会、全局消息、去重、历史和版主删除。缺用户编辑/撤回本人消息、临时消息与频道在线成员事件。 | 非作者无法编辑，更新和删除可到达原授权观察者。 |
| 通知和公告 | 部分 | 有收信人持久通知、已读、分页、SSE 唤醒。缺通用个人/批量/全服公告接口、在线临时通知和运营查改删。 | 离线重连恢复持久消息，大批公告分段投递且可控。 |

[Nakama 玩家 API][api] · [队伍实现][party] · [渠道认证][ap] · [通知][notify] · [Astra 账号](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/auth.go) · [渠道适配](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/platforms.go) · [好友](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/social.go) · [队伍](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/parties.go) · [公会](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/guilds.go) · [聊天](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/chat.go) · [收件箱](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/notifications.go)

## 排行、支付与运维

| 能力 | 状态 | Astra 语义与缺口 | 验收判据 |
| --- | --- | --- | --- |
| 通用榜单和附近名次 | 部分 | 按模式、赛季、胜场分页。缺 score/subscore、取最大/最小/累加、玩家附近排名及排名缓存。 | 同分稳定排序，附近名次分页，重置前后独立。 |
| 周期赛事和计划任务 | 部分 | 单次赛事、报名、权威胜场、截止与冠军幂等结算已有。缺周期重置、限次及通用结束/重置回调。 | 双宿主同一截止点、停机错过触发时只结算一次。 |
| 一次性购买、订阅和退款 | Steam 已接入 | Steam 核验发货、整单退款、订阅续费与取消、付款冲销和权益对账已通过双宿主验收。移动商店的票据验证与通知按上线渠道接入。[Steam 处理规则](COMMERCE.md) | 商户沙箱验证重复和乱序更新均可追溯，游戏资产与订阅权益各按对应付款处理。 |
| 运营验证和细粒度权限 | 部分 | 玩家和运营会话分离、角色权限及审计已有。缺细粒度 ACL 模板、TOTP MFA、恢复码。 | 恢复码单次生效，低权限客服仅能执行已授权操作。 |
| 客服、账户与数据运维 | 部分 | 可封禁、踢人、查询角色资产流水、幂等补发。缺账号备注、单账户完整导入/导出及跨资源客服检索。 | 单工单串起操作者、对象与结果，敏感字段有独立读取权限。 |
| 存档、群、商品与通知管理 | 部分 | 玩家端已提供这些服务的子集。运营端缺存档集合/索引查询、批导入、对订单/订阅/群组的完整管理目录。 | 单独验证各管理路由的权限、分页、审计、失败回滚。 |
| 运行设置、审计与 API 浏览器 | 部分 | 已有运行配置目录、定时灰度发布、审计读取。缺按操作者/动作检索审计、发现扩展路由、按当前权限浏览/调用已注册 API。 | 操作可追溯，限权浏览器不显示或执行未授权入口。 |
| 宿主监控、路由指标 | 部分 | tick 直方图、AOI、输入、网络回溯和 outbox 积压已有。缺按稳定路由/结果统计请求耗时和流量、扩展自定义指标。/metrics 通过 dashboard 读取数据库总量，数据库异常时本地视图也受影响。 | 压慢数据库时仍能区分模拟/网络/连接池开销，标签数不会随着玩家 ID 增长。 |
| 外部 LiveOps、批量破坏性操作 | 可选 | Astra 有实验配置和审计。Nakama 定义的 Satori 能力依赖独立外部产品。运营“一键删除全服数据”不进入默认底座优先级。 | 每个接入能力单独明确权限、备份、恢复与演练责任。 |

[Nakama 排名缓存][rank] · [周期调度][sched] · [订阅][sub] · [运营协议][console] · [ACL 模板][acl] · [指标][metrics] · [Astra 榜单](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/leaderboards.go) · [赛事](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/tournaments.go) · [Steam](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/steam.go) · [运营 HTTP](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/http_admin.go) · [配置发布](https://github.com/kiroeko/astra-wanderer/blob/8f53e30d8670d7454a6a2a5a0679e35f07fe65f2/server/backend/config_releases.go)

## 源码覆盖与边界

以下文件族采用互斥分组，可在本地固定 Git 提交核对。源文件数衡量审计范围，每个能力行的完成度仍由其语义和验收判定。

| Nakama `server/` 的生产文件族 | 文件数 | 归属 |
| --- | ---: | --- |
| `api*.go` | 21 | 玩家入口，按身份、社交、房间、匹配、存储、商业与自定义 RPC 拆入各节。 |
| `console*.go` | 23 | 控制台身份、ACL、审计、资源管理、API 浏览器、扩展和 Satori。 |
| `core*.go` | 18 | 持久领域与跨资源事务，core_file 是模块读文件工具。 |
| `runtime*.go` | 24 | 共用运行时、事件队列，Go/JS/Lua 的注册、上下文、日志、服务绑定与模块工具。 |
| `pipeline*.go` | 8 | 实时分发，覆盖频道、房间、匹配、队伍、ping、RPC、状态。 |
| `match*.go` / `party*.go` / `leaderboard*.go` | 6 / 3 / 3 | 房间循环、匹配、队伍、排名与计划任务。 |
| `session*.go` / `status*.go` / `socket_ws` / `tracker` / `stream_manager` / `message_router` | 3 / 2 / 1 / 1 / 1 / 1 | 连接、成员、关注与消息路由。 |
| `metrics*.go` / `db*.go` / `storage_index` | 3 / 2 / 1 | 可观察性、数据库及索引。 |
| `authenticate_provider_registry` / `iap_provider_registry` / `fleet_manager_callback_handler` | 各 1 | 可插拔的身份、IAP 和舰队供应。 |
| `login_attempt_cache` / `jwt` / `mfa` / `encryption` | 各 1 | 登录、会话、运营验证与加密辅助。 |
| `config` / `logger` / `shutdown` / `map` | 各 1 | 配置、日志、关服及并发工具。 |
| 合计 | **132** | 文件族均有归属，语言包装与生成代码不重复计数。 |

同时核对 `apigrpc/`、`console/console.proto`、vendored `nakama-common/rtapi/realtime.proto` 作为协议根。渠道能力来自 `social/`、`iap/`、`internal/satori/`，还有排名与解释器工具、`migrate/` 的数据库结构、`build/` 的镜像和 `sample_go_module/` 的模块示例。其余第三方源码、前端静态资源、生成绑定及发布工具不单独算作游戏底层能力。

本表只描述上述两个固定提交之间的差异。表中“验收判据”用于日后复核。本次盘点没有把这些能力登记为已交付。

[ns]: https://github.com/heroiclabs/nakama/tree/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server
[api]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/apigrpc/apigrpc.proto
[console]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/console/console.proto
[rt]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/vendor/github.com/heroiclabs/nakama-common/rtapi/realtime.proto
[match]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/match_handler.go
[registry]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/match_registry.go
[tracker]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/tracker.go
[stream]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/stream_manager.go
[router]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/message_router.go
[mm]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/matchmaker_process.go
[go-runtime]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go.go
[events]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_event.go
[fleet]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/fleet_manager_callback_handler.go
[storage]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_storage.go
[multi]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_multi.go
[index]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/storage_index.go
[wallet]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_wallet.go
[party]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/party_handler.go
[ap]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/authenticate_provider_registry.go
[notify]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_notification.go
[rank]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/leaderboard_rank_cache.go
[sched]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/leaderboard_scheduler.go
[sub]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_subscription.go
[acl]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_template.go
[metrics]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/metrics.go
