# 服务端能力逐项登记

用于核对要补进 Astra 通用层的行为。上游固定为 Nakama `e33f5e72` 与 Colyseus `8ddb8531`。Astra 的首次对照基线是拆层后的 `7b8f1ea`，当前进度依据下方验收记录及细项链接更新。同一能力可以从不同协议或扩展接口调用。比较时以调用方能观察到的行为为准，在 Go、PostgreSQL、GNS 或已有 C# SDK 中实现相应语义即可。[差距总览](../CAPABILITIES.md) · [平台和玩法边界](../SCHEDULING.md)

| 明细 | 核对入口 |
| --- | --- |
| [开放世界联机基础设施复核](INFRASTRUCTURE_REVIEW.md) | 当前原生多人路线、剩余语义差异、代码所有权和上线验收优先级。 |
| [Nakama 玩家与实时](NAKAMA_PLAYER.md) | 玩家服务的 90 个 RPC，实时 `Envelope.message` 的 50 个字段。请求、响应和推送分别登记。 |
| [Nakama 运营](NAKAMA_CONSOLE.md) | Console 服务的 94 个 RPC、22 个根配置键，以及协议之外的运营入口。 |
| [Nakama 启动配置逐项对照](NAKAMA_CONFIGURATION.md) | 22 个根键与 140 个配置叶子路径，区分生效行为、替代方案和按需能力。 |
| [Nakama Go 扩展](NAKAMA_RUNTIME.md) | `Initializer` 的 203 个方法、`NakamaModule` 的 151 个方法、`Match` 和 `MatchDispatcher` 的 11 个方法。 |
| [Nakama JavaScript、Lua 与 Go 的扩展差异](NAKAMA_SCRIPTING.md) | 对照实际导出与调用上下文，记录玩家事件、调用身份、进程缓存及宿主工具的缺口。 |
| [Nakama 身份与商店适配器](NAKAMA_PROVIDERS.md) | 对照 43 个玩家入口及各供应器的身份、收据、订阅、退款与对账边界。 |
| [Colyseus 核心与配套服务](COLYSEUS.md) | 103 个核心方法入口、98 条行为记录和 21 个顶层包目录。 |
| [Colyseus 房间扩展、运营检查与压力测试](COLYSEUS_COMPANIONS.md) | 按插件、运营检查、负载客户端及测试工具列出 13 组可观察行为。 |
| [Colyseus 基础设施与发行包](COLYSEUS_INFRASTRUCTURE.md) | 核对工作区及嵌套包的目录驱动、传输、认证、运营资源和部署。 |

**已有**和**部分**依据 Astra 的对应入口及语义。**缺失**记录下一项可验证的行为。**从属**用于随请求交付的回执或同一能力的包装。**按需**用于渠道、部署形态和外部产品。**待核**表示覆盖或等价性仍需查证。**范围外**记录已明确排除的上游能力。[联机实现范围](../ARCHITECTURE.md#联机实现范围)

## 当前进度估计

此前登记的 139 组与收尾复核补登记的五组均已验收，合计 144 / 144。这个分母对应当轮登记范围，后续发现的差异和发布验收由[基础设施复核](INFRASTRUCTURE_REVIEW.md)跟踪。同一行为跨 Go、HTTP、GNS 和 SDK 暴露时只计一组。预发布 v1 的具体入口按仓库协议验证。各发行渠道、商业服务及替代实现见采用决策。[逐项明细](NAKAMA_RUNTIME.md) · [运营与配套](COLYSEUS.md)

| 能力分组 | 通过 / 适用 | 验收范围 |
| --- | ---: | --- |
| 宿主、部署与租约 | 13 / 13 | 当前登记的能力组均已验收。实际部署分别核对公网地址、安全凭据和入口配置。[Colyseus 基础设施](COLYSEUS_INFRASTRUCTURE.md) |
| 实时网络与房间扩展 | 23 / 23 | 当前登记的适用能力组均已验收。[Nakama Go 扩展](NAKAMA_RUNTIME.md) |
| 大厅、匹配和队伍 | 14 / 14 | 当前登记的适用能力组均已验收。[匹配和大厅细项](COLYSEUS.md#匹配远程调用大厅和队列) |
| 账号与社区 | 21 / 21 | 当前登记的能力组均已验收。[Nakama 玩家能力](NAKAMA_PLAYER.md) |
| 持久化与经济 | 16 / 16 | 当前登记的能力组均已验收。索引的外部依赖和再投影另见明细。[Nakama Go 扩展](NAKAMA_RUNTIME.md) |
| 排名、赛事与配置 | 17 / 17 | 通用主分和次分已接入赛事生命周期。[Nakama Go 扩展](NAKAMA_RUNTIME.md) |
| 运营工作流 | 27 / 27 | 当前登记的能力组均已验收。[Nakama 运营能力](NAKAMA_CONSOLE.md) · [Colyseus 运营能力](COLYSEUS.md#配置状态同步平台服务和客户端配套) |
| 基础设施与工具 | 13 / 13 | 当前登记的适用能力组均已验收。[Nakama 脚本与 Go 上下文](NAKAMA_SCRIPTING.md) · [Colyseus 基础设施](COLYSEUS_INFRASTRUCTURE.md) |

下面的交付记录是具体通过的验收项，能力分组可以对应多条记录。新增上游、部署目标或发现漏计能力组时，在本节标注分母变化。收尾时继续逐项核对能力表中的状态和验收证据。

## 从明细转成通用层任务

| 行为 | 对照 | 验收 |
| --- | --- | --- |
| 更新运行中房间的发现条件 | Nakama 的 `MatchLabelUpdate`，Colyseus 的 `setMetadata` 和 `setMatchmaking`。Astra 已有创建时标签和过滤。 | 第二宿主用新标签搜到原房间，旧标签移除。关闭房间的显式设置在容量变化后仍生效。 |
| 受信服务向房间发命令并等答复 | Nakama 的 `MatchSignal` 和 Colyseus 的跨进程房间调用。玩家消息的授权和回执另验。 | 能路由到正确宿主，进入房间串行处理，给出应答、超时或关房结果。改变权威状态的输入可回放。 |
| 多对象读写与跨资源组合提交 | Nakama 的 `StorageRead`、`StorageWrite`、`StorageDelete` 和 `MultiUpdate`。 | 批读按对象授权。原子写或删的末项冲突会撤回整个批次与索引变化。组合事务失败时，账号、对象、余额和流水一起回滚。 |
| 聊天历史翻页和断线后补读 | Nakama 的 `ListChannelMessages` 和模块调用 `ChannelMessagesList`。 | 可以向旧历史翻页，并从保存的进度取新消息。两个频道的游标不能混用，重连后查询仍要授权。 |
| 榜单和赛事单条成绩管理 | 玩家请求、运营操作与 Go 模块调用涉及不同权限，底层删除可复用。 | 删除只影响指定玩家及榜单周期，重试保持同一结果，其他人的可见名次立即反映变化。 |

实现时优先使用已有 Go 接口、PostgreSQL 事务和消息入口。房间目录、分页、会话或资产能力由平台提供，具体玩法决定调用时机、数据和规则。验收覆盖实际调用入口和失败路径，进度以联测结果为准。

## 已交付的能力

| 行为 | 当前边界与验收 |
| --- | --- |
| 房间准入反馈和权威处置 | 每房准入插件检查已提交状态，拒绝接管时原连接保持。提交权威帧后执行踢人并撤销恢复凭据。真实 GNS 和 C# 验收。[房间插件](../ROOM_PLUGINS.md#生命周期与顺序) |
| 可信单会话实时断开 | 双宿主精确定位该次登录的 GNS 和 SSE；验证同账号其他会话、票据的原登录归属、原 HTTP 凭据及 Redis 故障回退。[实时断开](../PLATFORM_EVENTS.md#定向断开一次游戏登录的实时连接) |
| 受信私有账号批查 | 按账号 ID 取受控投影，保持请求顺序。真实 PostgreSQL 验证字段权限、封禁可查询及删除隔离。[账号批查](../ACCOUNTS.md#按-id-批量读取账号) |
| 权威流水附注 | 双宿主验证并发幂等、审计回滚、稳定续页和原余额及收据完整，真实 Chromium 验证丢失响应后同键重试。[资产流水附注](../BACKEND.md#资产流水附注) |
| 提前结束赛事 | 未结算赛事可取消，已提交成绩保留，待结算和进行中任务由数据库裁决。双宿主、C# 和 Chromium 验证取消、竞态和周期接续。[赛事](../TOURNAMENTS.md) |
| 独立榜单、赛事、公会的定义批查 | 受信 Go 按稳定实例 ID 批查。双宿主验证同键重建、取消赛事历史、公会解散和私有字段隔离。[PostgreSQL 回归](../../../server/platform/backend/definition_lookup_postgres_test.go) |
| 受信 Go 跨宿主房间目录 | 用稳定实例 ID 读取另一宿主的摘要，或按标签、可见性和连接人数分页。真实双宿主验证子房、租约过期和游标范围，保留单宿主目录。[目录协议](../ROOM_INSPECTION.md#可信-go-目录查询) |
| 公会成员筛选与批量处置 | 按角色分页和成批踢出、升职及降职。真实双宿主和 C# 验证名单可见性、末项失败回滚、会长移交后的权限和踢出后聊天撤权。[名单和批量操作](../GUILDS.md#名单分页和成批成员操作) |
| 类型化运营扩展写操作 | 受信 Go 针对单一账号注册写操作，沿用运营权限、界面确认、领域授权和现有幂等凭据。真实 PostgreSQL 验证撤权、回执清理、回调和审计失败共同回滚，Chrome 验证响应丢失后同键重试。[运营调用](../OPERATIONS.md#运营台) |
| 通用赛事计分 | 单次和周期赛事采用主分和次分，共享分数榜规则。真实双宿主验证提交、撤销成绩、精确名次、幂等、尝试次数、跨期、取消和结算。公开修正保留原冠军及奖励。[赛事计分](../TOURNAMENTS.md#主分和次分) |
| 可信业务自定义指标 | 对照 Nakama 的计数、数值仪表和耗时指标。启动声明有限标签序列，两个实际玩法写入，验证并发记录及 PostgreSQL 不可达时的抓取。[接口及回归](../BACKEND.md#业务自定义指标) |
| 跨宿主运营房间目录 | 支持在独立入口分页查询当前权威房间，覆盖私密房、子房、投影缺失和宿主不可达。万房目录每页一次共享数据库查询。真实浏览器验证远端详情、准入和关房。[协议及测试](../ROOM_INSPECTION.md#跨宿主房间目录) |
| 多拥有者存档导入 | 对照 Nakama Console 文件导入。JSON、CSV 都提供预览及条件应用，支持玩家和系统拥有者。验证末项冲突整体回滚、幂等、索引一致性、审计脱敏及浏览器大整数保真。[协议及测试](../DATA.md#批量导入) |
| 按集合授权运营存档 | 对照 Colyseus CL-D10。双宿主和真实浏览器验证管理员授撤、空权限隔离、既有对象更新和跨宿主重试再次授权。[协议及测试](../DATA.md#运营存档管理) |
| 权威房间与席位分析 | 对照 Colyseus CL-D09。实际 GNS 验证首次接入、原席恢复、释放与租约失效。日志重放幂等，运营查询区分 `analytics.read` 和关联账号查看。[协议及测试](../PLATFORM_EVENTS.md#postgresql-持久分析) |
| 跨宿主通用实时流 | 对照 Nakama `StreamUser*` 和 `StreamSend*`。两个宿主、Redis 和独立运行的 C# SDK 验证授权、定向收发、短期重读、接管、清理与 Redis 故障回退。[协议及测试](../REALTIME_STREAMS.md) |
| 具名 HTTP 操作与运营目录 | 对照 Nakama `RegisterRpc`、`ListApiEndpoints`、`CallApiEndpoint` 及 Colyseus CL-P07。真实双宿主与 Chromium 验证类型输入、超时、钩子、OpenAPI、读权限、实际调用和审计。[协议及测试](../OPERATIONS.md) |
| 玩家批查成绩和续页赛事 | 三类榜单按角色批查，赛事可以从目录和榜首继续分页。双宿主核对赛季隔离、绝对名次和历史更正，C# 与 Godot 使用当前 v1 页结构。[通用分数榜](../LEADERBOARDS.md) · [赛事协议](../TOURNAMENTS.md#http-和客户端) |
| 独立撤销游戏会话与解除渠道绑定 | 运营网页和跨宿主真实 GNS 验证解绑仅撤对应渠道的席位，全撤撤销旧代次并允许重新登录，重试保留新席位。[协议及测试](../ACCOUNTS.md#运营撤销会话和解除渠道绑定) |
| 跨角色账号流水 | 运营可按账号与日期读多个角色的资产变动。PostgreSQL 与 Chromium 验证权限、日期边界、分页和精确流水 ID。[协议及测试](../BACKEND.md#角色资产对账) |
| 数据库故障时的本机指标 | HTTP 路由指标和 PostgreSQL 池指标已接入，同一运行进程切断 PostgreSQL TCP 后仍能抓取，重连后恢复聚合。[协议及测试](../BACKEND.md#运行指标) |
| 批量查询公开玩家资料 | 对照 `GetUsers`。HTTP 和 C# 按一组已知账号 ID 读取允许访问的公开资料。Go 与 SDK 双宿主回归覆盖双向屏蔽、公开字段和请求顺序。[接口](../SOCIAL.md#玩家接口) · [PostgreSQL 回归](../../../server/platform/backend/social_directory_postgres_test.go) |
| 运行中修改房间标签与列表可见性 | 对照 Nakama `MatchLabelUpdate` 和 Colyseus CL-R13/CL-R14 的目录行为。双节点验证房主和运营权限、旧标签移除、新标签发现、创建重试与宿主租约。运行中调容另行跟踪。[目录入口](../../../server/platform/backend/room_listing.go) · [双节点回归](../../../server/platform/backend/room_listing_postgres_test.go) |
| 存档批读、条件批写和批删 | 对照 `ReadStorageObjects`、`WriteStorageObjects`、`DeleteStorageObjects`。真实 PostgreSQL 验证跨集合、权限、并发冲突及对象与索引整批回滚。对象权限与跨资源 `MultiUpdate` 的增补验收见下表。[批量接口](../../../server/platform/backend/storage_batch.go) · [持久数据](../DATA.md) |
| 账号云存档槽 | 对照 Colyseus CL-D06。玩家与运营能按账号和槽号使用条件读写、删除及只含元数据的目录。两个宿主验证同槽争用、重建后旧修订失效、JSON 大整数精度和大小限制。运营写删保留审计和原回执，账号注销清除槽位，归档恢复生成新修订。[协议](../DATA.md#账号云存档槽) · [玩家回归](../../../server/platform/backend/save_slots_postgres_test.go) · [运营回归](../../../server/platform/backend/operator_save_slots_postgres_test.go) |
| 单房间 Go 回调故障隔离 | 对照 Colyseus CL-R08 的异常隔离。房间报告故障原因并清理，另一房间继续工作。录制写入异常单独停止录制。回放可验证错误前已经写入的前缀。[故障回归](../../../server/platform/core/netcode/room_fault_test.go) |
| 聊天历史双向分页与续读 | 对照 `ListChannelMessages`、`ChannelMessagesList`。双节点分别验证旧历史和新消息、跨频道游标无效、失去成员资格后不能继续读。[实现](../../../server/platform/backend/chat.go) · [联测](../../../server/scripts/test_postgresql.py) |
| 收件人批量删除通知 | 对照 `DeleteNotifications`。C# 验证另一玩家不能删除、收件人可批量删除且可重试。保留事件键以防重复交付恢复已删除消息。运营通知管理单独跟踪。[收件箱](../../../server/platform/backend/notifications.go) |
| 每连接入站限额 | 对照 Colyseus CL-C04。解码前按消息数与载荷字节扣减额度，可靠消息超限时通知客户端并关闭连接。正常房间和重连路径通过真实 UDP 验收，Prometheus 可查触发原因。[配置](../CONFIGURATION.md) · [回归](../../../server/platform/core/netcode/receive_quota_test.go) |
| 运行中调整新席位容量与发票期限 | 对照 Colyseus CL-R15/CL-R16。降低容量不回收原席或原票，人工锁在扩容后仍须显式取消。双节点验证目录、座位校验与原票重试。[入口](../../../server/platform/backend/room_admission.go) |
| 乐观计算与存档冲突重试 | 对照 Nakama `StorageWriteRetry`。真实 PostgreSQL 用两个连接修改与新增依赖，校验读集变化后重算、取消和预算耗尽。[实现](../../../server/platform/backend/storage_retry.go) · [回归](../../../server/platform/backend/storage_retry_postgres_test.go) |
| 作者编辑与撤回聊天 | 对照 Nakama `ChannelMessageUpdate` 和 `ChannelMessageRemove` 的作者操作。双节点验证原 ID、内容时间戳、权限和幂等发送。客户端通过现有频道更新提示重新读取当前页。[入口](../../../server/platform/backend/http_social.go) |
| 角色附近名次 | 对照 Nakama `ListLeaderboardRecordsAroundOwner` 和 Colyseus CL-D07。验证同分稳定排序、榜单边缘、绝对位次和无成绩响应。胜场榜的评分类型仍按现有规则。[入口](../../../server/platform/backend/http_leaderboards.go) |
| 受信房间请求与回执 | 对照 Nakama `MatchSignal`。受信 Go 调用路由到房间权威宿主，按 tick 串行执行。双节点、超时、排队、持久提交失败及回放均有单独验证。[房间 API](../../../server/platform/backend/room_signal.go) · [核心回归](../../../server/platform/core/netcode/room_signal_test.go) |
| 具名角色钱包、流水和运营查询 | 对照 Nakama `WalletUpdate` 和 `WalletsUpdate`。有符号余额变更、流水、补发、归档和对账使用相同的币种键。PG 验证扣款竞争、零余额移除和账本失败回滚，真实双宿主与 Godot 验证金币交易保留其他币种余额和运营回执。[钱包协议](../DATA.md#钱包与资产流水) · [并发回归](../../../server/platform/backend/wallet_postgres_test.go) |
| 账号、对象、具名钱包组合事务 | 对照 Nakama `MultiUpdate`。真实 PostgreSQL 验证两个角色跨币种修改与资料、对象、索引一起提交，余额不足时整批回滚，重排请求跨宿主复用原收据。并发奖励交付沿用同一锁序，账号删除后共享收据只保留其他参与者的明细。[实现](../../../server/platform/backend/multi_update.go) · [回归](../../../server/platform/backend/multi_update_postgres_test.go) |
| 运行中移交队长、移除成员、解散队伍 | 对照 Nakama `party_promote`、`party_remove` 和 `party_close` 的成员管理行为。双宿主验证旧队长失权、成员移除、邀请失效与排队票撤销。[实现](../../../server/platform/backend/party_leadership.go) |
| 按票据 ID 取消排队 | 对照 Nakama `matchmaker_remove`。双宿主验证旧票的延迟取消请求不会撤销随后创建的票。[入口](../../../server/platform/backend/http_parties.go) |
| 按条件找房或建房 | 对照 Colyseus CL-M02 和 CL-M09。已有可加入房优先，同筛选请求跨宿主协调。迟到的远端创建请求要持有有效的建房权，已有票据可按原席重试。[实现](../../../server/platform/backend/room_join.go) |
| 单个对象读取和写入权限 | 对照 Nakama 对象权限检查。真实 PostgreSQL 验证隐藏对象从查询和索引分页剔除、权限变更和玩家写争用同一修订、批量禁写整批回滚。系统所有的对象另行登记。[实现](../../../server/platform/backend/storage_policy.go) |
| 按筛选订阅大厅快照与增量 | 对照 Colyseus CL-M16/CL-M17。验证双节点标签变化、可见性、离开结果集及重新订阅。慢客户端可收替换快照。[实现](../../../server/platform/backend/room_lobby.go) |
| 玩法注册玩家请求与应答 | 对照 Colyseus 的消息登记和请求应答。玩法可验证身份和载荷，回复只发原请求方，复用动作序号、缓存和可重放输入。弱网验证并发请求、错误载荷、超时及重连补发原结果。[时序和协议](../../network/PROTOCOL.md) |
| 客服备注与审计筛选 | 对照 Colyseus `NotesService` 和 Nakama `ListAuditLogs` 的筛选行为。真实双节点验证运营权限、新增重试、删除、分页和按操作者、动作、目标及时间检索。备注审计只记 ID。[备注入口](../../../server/platform/backend/account_notes.go) · [审计入口](../../../server/platform/backend/http_admin.go) |
| 独立分数榜 | 对照 Nakama `LeaderboardCreate`、`LeaderboardDelete`、评分操作及 Colyseus CL-D07。真实 PostgreSQL 验证升降序、次分、同分排序、附近排名、并发幂等及同名重建隔离。提供玩家 HTTP 与 C# SDK。[榜单规则](../LEADERBOARDS.md) · [PostgreSQL 回归](../../../server/platform/backend/leaderboards_generic_postgres_test.go) |
| 分数榜定期重置、历史与提分限额 | 对照 Nakama 的榜单重置、历史记录与 `maxNumScore`。使用在 PostgreSQL UTC 时间上对齐的固定周期。双宿主验证切窗、旧收据重放、历史排名、关闭周期的游标和每角色每周期提交限额。[周期与限额](../LEADERBOARDS.md) · [PostgreSQL 回归](../../../server/platform/backend/leaderboards_windows_postgres_test.go) |
| 分数榜 UTC 日历周期 | 对照 Nakama 的 cron 重置规则。支持五字段 UTC cron，真实 PostgreSQL 和 C# 验证月初、闰日、跨年、历史空窗和迟到写入。秒与年份字段仍在清单中。[日历规则](../LEADERBOARDS.md) · [PostgreSQL 回归](../../../server/platform/backend/leaderboards_calendar_postgres_test.go) |
| 分数榜周期结算回调 | 对照 Nakama `RegisterLeaderboardReset`。真实 PostgreSQL 验证两个宿主并发尝试、等待截止前在途成绩、结算失败回滚、另一个宿主接手和按序补跑。结算副作用与检查点使用同一个 PostgreSQL 事务。[回调规则](../LEADERBOARDS.md#周期结算回调) · [PostgreSQL 回归](../../../server/platform/backend/leaderboards_resets_postgres_test.go) |
| 周期赛事自动重开及历史 | 对照 Nakama 的开放时长、周期和赛事重置。双宿主与 C# 验证固定与日历计划、停机后分批补齐、每期独立报名、迟到胜场及一次性冠军奖励。[赛事文档](../TOURNAMENTS.md) · [PostgreSQL 回归](../../../server/platform/backend/tournaments_series_postgres_test.go) |
| 可恢复的赛事生命周期回调 | 对照 Nakama `RegisterTournamentReset` 与 `RegisterTournamentEnd`。双宿主验证计划边界、同监听器开放先于结束、失败重试和中断接手。结束回调读取冠军与奖励已结算的结果。[赛事回调](../TOURNAMENTS.md#开放和结束回调) · [PostgreSQL 回归](../../../server/platform/backend/tournaments_lifecycle_postgres_test.go) |
| 赛事报名容量、计分次数与补充次数 | 对照 Nakama 报名上限、`maxNumScore` 及追加次数。双宿主和 C# 验证最后名额、胜场与未得分尝试、补充幂等和原赛期计数。赛事额度耗尽时普通房间奖励继续结算。[赛事额度](../TOURNAMENTS.md#报名容量与计分次数) · [PostgreSQL 回归](../../../server/platform/backend/tournaments_attempts_postgres_test.go) |
| 字符串和枚举匹配条件 | 对照 Nakama `StringProperties` 和 Colyseus CL-M18 的候选组比较。各属性条件须同时满足，每个属性命中任一候选值即可。组内任意两张票都须双向通过。真实双宿主验证约束和幂等，并通过 C# SDK 联测。[匹配协议](../BACKEND.md#大厅筛选与实时更新) · [PostgreSQL 回归](../../../server/platform/backend/match_strings_postgres_test.go) |
| 可插拔匹配比较与房间计划 | 对照 Colyseus CL-M18 的 `compare` 和 `onGroupReady`。真实双宿主验证候选限制、持久化房间计划接手、计划前取消及回调异常时其他玩法继续运行。[玩法扩展](../MATCHMAKING.md) · [PostgreSQL 回归](../../../server/platform/backend/match_policy_postgres_test.go) |
| 有界批次匹配策略 | 对照 Nakama `RegisterMatchmakerProcessor`。同一玩法一次选择多组，以真实 PostgreSQL 验证候选上限、整队约束、超时、跨宿主游标和确认，以及最后一张票到期时回滚全部认领。[整批选择](../MATCHMAKING.md#一轮选择多组) · [回归](../../../server/platform/backend/match_group_postgres_test.go) |
| 可登记的玩家 REST 前置与后置钩子 | 账号、会话、关系、存档、排名、公会、购买和目录入口复用 Go 的类型化登记器。真实 PostgreSQL 双宿主验证凭据隔离、授权和修订、组合查询固定范围，以及后置失败时保留已提交结果。 [范围和回归](../OPERATIONS.md#现有-rest-入口) · [上游逐项](NAKAMA_RUNTIME.md#玩家-api-前置与后置钩子) |
| GNS 动作钩子 | 按已登记的动作种类校验或改写输入，提交后观察权威回执。测试覆盖超时、原席重连、原始载荷和最终命令的回放校验，并通过真实 UDP 交付验证。 [测试](../../../server/platform/core/netcode/room_action_hooks_test.go) · [真实 GNS](../../../server/game/native/action_hooks_udp_windows_test.go) |
| 认证实时会话生命周期 | 对照 Nakama 的实时会话开始和结束回调。真实双宿主 SSE 验证多个订阅共用一条连接事件、原 presence 恢复、撤权和宿主关闭。真实 GNS 验证首次、原席恢复、主动离开、到期和失去权威。 [Go 接口及验收](../PLATFORM_EVENTS.md#认证实时会话的生命周期) |
| 权威房间名单推送 | 由承载房间的宿主从实际席位发布名单，与聊天和 AOI 分离。双宿主与真实 GNS 验证原席恢复、关房、租约回收、会话撤销、隐藏成员及入口转发不会重复观察。 [协议和验收](../BACKEND.md#权威房间成员流) |
| 批量业务通知和在线投递 | 可信 Go 可原子写入多账号持久通知、定向在线通知和显式广播。真实 PostgreSQL、Redis 与 C# 验证回滚、跨宿主幂等、活跃连接隔离及断线不补发。 [调用规则](../BACKEND.md#批量业务通知与在线投递) |
| 存档索引组合查询和字段排序 | 在已声明索引上使用必选及备选条件、两级排序、并列和缺值分页。真实 PostgreSQL、Chromium、C# SDK 验证超安全整数精度、ACL、跨宿主游标及集合撤权。 [查询协议](../BACKEND.md#按对象条件进入存档索引) · [回归](../../../server/platform/backend/storage_query_postgres_test.go) |
| 聊天临时消息及有序载荷 | 按连接选持久或临时模式，沿同一授权频道接收按提交顺序交付的完整新消息。真实 PostgreSQL、Redis、C# 验证失权、屏蔽、房间链路换代和临时消息的断线及备份边界。 [聊天协议](../SOCIAL.md#聊天频道成员流) · [回归](../../../server/platform/backend/chat_live_postgres_test.go) |
| 存档索引的对象元数据条件 | 同一个声明式规则读取对象值、所有者、键、修订和权限等元数据。双宿主 PostgreSQL 验证回填、权限单独变更引发的索引更新及读取 ACL。 [索引规则](../BACKEND.md#按对象条件进入存档索引) · [回归](../../../server/platform/backend/storage_index_filters_postgres_test.go) |
| 精确批量维护通知 | 受信模块按接收账号和 ID 批读、隐藏通知并修正业务通知。验证跨宿主唤醒、整批失败、十进制精度与原投递重试保留更正和删除。 [通知维护](../BACKEND.md#受信通知维护) |
| 从绝对名次读取榜单 | 受信 Go 获取游标，玩家 HTTP 和 C# 可以跳页。真实双宿主验证同分、历史窗、升降序、权限及锚点删除后的续页。 [榜单协议](../LEADERBOARDS.md#玩家查询) |
| 可信跨宿主调用的追踪上下文 | 已登记 Go 操作、前后置和权威房间信号使用同一宿主生成 ID。双宿主用例核对现场日志、认证、取消和原始请求头隔离。 [操作协议](../OPERATIONS.md) · [回归](../../../server/platform/backend/room_signal_postgres_test.go) |
| 计划关房的结算期限 | 用户或宿主计划关闭时，仍在推进的权威世界得知原因和截止 tick。验证正常事件提交、v1 回放、同时等待其他房间、期限、强制回滚与租约失效。 [计划关闭房间](../BACKEND.md#计划关闭房间) · [真实双宿主](../../../server/platform/backend/room_termination_postgres_test.go) |
| 候选索引与逐票放宽 | 对照 Nakama 的候选索引和 Colyseus CL-M20 的等待规则。按地区、标签和字段缩小候选，再双向核验约束。每轮有工作上限，搜索可取消并从后续票据继续。真实双宿主验证独立等待阶段、硬约束、跨宿主确认和席位分配。启动校验和运营台可查自定义阶段。[等待阶段](../MATCHMAKING.md#等待阶段) · [PostgreSQL 回归](../../../server/platform/backend/match_wait_postgres_test.go) |
| 大队列公平性与排队监控 | 对照 Nakama 候选检索、`GetMatchmakerStats` 和 Colyseus CL-M19/20 队列推进。双调度宿主验证超过旧窗口的同模式配对、进程接手续跑，以及实际分房阻塞期间另一模式入队、成组和取消。玩家可读匿名摘要，运营台有各节点延迟分位数。[负载回归](../../../server/platform/backend/match_load_postgres_test.go) · [权限和指标回归](../../../server/platform/backend/match_queue_stats_postgres_test.go) |
| 游客登录与原账号转正 | 对照 Nakama `AuthenticateDevice`、`LinkEmail` 和 Colyseus CL-I07 的匿名转正。真实 PostgreSQL 验证跨宿主并发创号、已占用邮箱、重试、原会话与房间预留，以及角色、存档和资产归属。C# SDK 在两个 Windows 宿主上验证关闭 SMTP 时照常转正。[玩家接口](../ACCOUNTS.md#游客登录和转正) · [PostgreSQL 回归](../../../server/platform/backend/guest_auth_postgres_test.go) |
| 可选邮箱所有权验证 | 对照 Colyseus CL-I07 的确认邮件。真实 PostgreSQL 和测试发送器验证跨宿主确认、限流、过期、重复确认、邮箱变更与恢复旧地址后的旧码失效。运营账号详情按身份资料权限展示状态。[玩家接口](../ACCOUNTS.md#邮箱所有权验证) · [PostgreSQL 回归](../../../server/platform/backend/email_verification_postgres_test.go) |
| 玩家自助导出与删除 | 对照 Nakama 玩家 `DeleteAccount` 和单账号导出语义。真实 PostgreSQL 验证快照归属、事务失败回滚、延迟奖励及保留历史。两个 Windows 宿主与 C# SDK 验证再次认证、回执、跨宿主会话撤销、GNS 驱逐与共享房间中的队友继续游玩。[接口与保留范围](../ACCOUNTS.md#自助导出与删除) · [联测](../../../client/network/Astra.Network.Tests/AccountDataChecks.cs) |
| 运营导出与注销单个玩家 | 对照 Nakama Console `ExportAccount`、`DeleteAccount`。运营台可下载私有归档、确认提交以及按账号 ID 查询。真实 PostgreSQL 与双宿主验证权限、目标隔离、下载前撤销会话、持久注销、跨宿主重试与审计保留。[运营协议](../ACCOUNTS.md#运营导出与注销) · [联测](../../../server/scripts/postgres_operator_accounts.py) |
| 编辑账号公开显示名 | 对照 Nakama 玩家和 Console 的 `UpdateAccount` 资料更新。玩家 C# SDK、运营台和可信 `MultiUpdate` 使用同一修订。真实 PostgreSQL 验证并发只提交一笔、旧表单冲突、权限与审计、幂等重试及会话继续可用。[接口与修订](../ACCOUNTS.md#公开资料编辑) · [并发回归](../../../server/platform/backend/account_profile_postgres_test.go) |
| 运营恢复现有账号与从归档创建玩家 | 对照 Nakama Console `ImportAccount`、`ImportAccountFull`。运营台先显示可恢复的数据。真实双宿主验证目标账号继续登录、新账号独立登录、角色映射、存档替换、资产净变动、农场、房间冲突和跨宿主幂等。PostgreSQL 验证晚期写入冲突整笔回滚，另一玩家可写相同存档集合。[导入协议](../ACCOUNTS.md#导入账号归档) · [双宿主联测](../../../server/scripts/postgres_operator_accounts.py) |
| 聊天频道成员流 | 对照 Nakama `channel_join`、`channel_leave` 和 `channel_presence_event`。真实 PostgreSQL 双宿主验证隐身、独立会话、跨宿主接管、退出与归属撤销、过期清理。C# 双宿主验收实际 GNS 房间和私聊。远端房间短暂不可达时保留原名单，恢复后可继续收增量。[接口与事件](../SOCIAL.md#聊天频道成员流) · [频道回归](../../../server/platform/backend/chat_presence_postgres_test.go) · [房间回归](../../../server/platform/backend/chat_presence_room_postgres_test.go) |
| 自动匹配的分组确认 | 对照 Colyseus CL-M21 与 CL-C16。可按模式要求全员同意后才分配席位。双宿主验证整队、拒绝、超时、旧批次、SSE 进度及并发最后一票。[匹配确认](../MATCHMAKING.md#匹配确认) · [PostgreSQL 回归](../../../server/platform/backend/match_confirmation_postgres_test.go) |
| 按键注册与校验玩法配置 | 对照 Colyseus CL-I06、CL-D01 和 CL-D02。React 运营端展示规则及默认值，服务端拒绝错误字段。真 PostgreSQL 和双宿主验证默认、无效旧值及定时灰度，Godot 使用的 C# SDK 连进恢复农场并实际采收获奖。[玩法配置](../CONFIGURATION.md#玩法配置发布) · [联测](../../../server/scripts/test_postgresql.py) |
| 玩家动态分群与按受众发布配置 | 对照 Colyseus CL-D08。可信 Go 代码登记规则，运营按需查人数及有限字段的成员目录。真 PostgreSQL 和双宿主验证创角后即时入群、注册时间基准、运营权限、原桶灰度交集和非成员回退。回归也覆盖定时生效、幂等审计、恢复默认和玩家响应中的分群标识隐藏。[分群协议](../CONFIGURATION.md#玩家分群) · [双宿主联测](../../../server/scripts/postgres_segments.py) |
| 玩法配置批读、订阅与恢复默认 | 对照 Colyseus CL-D01、CL-D03 和 CL-D04。双宿主 SDK 验证逐键订阅、按时激活、分页、重置和重连。PostgreSQL 验证取消的旧排期不会重新生效，跨宿主重试只记一条审计。[配置订阅](../CONFIGURATION.md#批读和订阅) · [联测](../../../client/network/Astra.Network.Tests/ConfigLiveChecks.cs) |
| 数据库短断连后的实时投影 | 对照 Colyseus CL-I03。真实断开一台宿主到 PostgreSQL 的 TCP 路径，同时在另一宿主写入变更。连接恢复后验证现有大厅和在线订阅追平，新连接重建当前投影，取消的关注与订阅保持移除。[故障验收](../../../server/scripts/postgres_live_recovery.py) |
| Redis 跨宿主唤醒与断线重订 | 对照 Colyseus CL-P01、CL-I03 的跨宿主通知。数据库提交后才发布提示。双宿主通过真实 Redis 验证配置、大厅、匹配、在线状态的定向刷新，首次启动不可达和活动连接中断时都能走 PostgreSQL 补读。重新订阅后原 SSE 继续，重复提示只读取同一个持久修订。[Redis 回归](../../../server/scripts/redis_live_recovery.py) · [启动配置](../CONFIGURATION.md#redis-跨宿主通知) |
| 可复用房间 SDK 测试夹具 | 对照 Colyseus CL-X13。演练与农场使用同一个夹具。验收覆盖同步基线、下一权威快照、指定动作回执、记录变更和超时诊断。[房间测试](../ROOM_TESTING.md) |
| 宿主关闭前后钩子 | 对照 Colyseus CL-H04。正式 Windows 宿主验证关闭前钩子、排空期间拒绝新房，以及释放 HTTP、GNS、PostgreSQL 租约和效果日志后运行关闭后钩子。错误仍会进入停机结果。[关闭流程](../BACKEND.md#宿主关闭钩子) |
| 可搜索队伍与入队审批 | 对照 Nakama `ListParties`、`party_create`、`party_join`、`party_accept` 和 `party_join_request_list`。双宿主验证目录过滤、申请与审批、末席并发、到期及成员变动原子撤票。[队伍协议](../PARTIES.md) · [PostgreSQL 回归](../../../server/platform/backend/party_directory_postgres_test.go) |
| 实时队伍变更与队内数据中继 | 对照 Nakama `party_presence_event`、`party_leader`、`party_close` 和 `party_data_send`。PostgreSQL 与双宿主 SDK 验证成员、队长、解散、二进制数据、原发送会话免回显以及过期和慢连接缺口。保留账号级持久成员，队内数据面按游戏会话授权。[实时队伍协议](../PARTIES.md#实时队伍与数据中继) · [PostgreSQL 回归](../../../server/platform/backend/party_live_postgres_test.go) |
| 好友在线状态订阅 | 对照 Nakama `status_follow`、`status_unfollow`、`status_update` 和 `status_presence_event`。双宿主经 PostgreSQL 和 C# SDK 验证快照、状态、在线期限、主动离线、取消关注和断线后重建。关注只授予好友，拉黑和解除好友会移除订阅。通用实时流另行跟踪。[在线协议](../BACKEND.md#好友在线状态订阅) · [PostgreSQL 回归](../../../server/platform/backend/presence_postgres_test.go) |
| 运营 TOTP 绑定、登录和恢复 | 对照 Nakama `AuthenticateMFASetup`、`RequireUserMfa` 和 `ResetUserMfa`。真实双宿主验证挑战替换、验证步重放拒绝、恢复码竞争、账号级验证码限流、策略更改与会话撤销。支持 React 登录/绑定，策略管理通过运营 API。[验证器流程](../BACKEND.md#运营二次验证) · [PostgreSQL 回归](../../../server/platform/backend/operator_mfa_postgres_test.go) |
| 运营密码失败限制和一次性重置 | 对照 Nakama `Authenticate`、`ResetUserPassword` 和 `AuthenticatePasswordChange`。双宿主验证密码与验证器入口共享账号级限制、锁定到期、签发权限、旧码替换与过期、并发核销与会话撤销。React 运营台可签发和兑换。[密码保护](../BACKEND.md#运营密码锁定与重置) · [PostgreSQL 回归](../../../server/platform/backend/operator_password_postgres_test.go) |
| 运营人员邀请、状态与撤权 | 对照 Nakama `AddUser`、`GetUser`、`ListUsers` 和 `DeleteUser`。双宿主验证邀请码替换、过期、单次兑换、模板修订、强制验证器及撤权。共享账号退回玩家角色时，玩家存档和会话继续有效。[运营人员](../OPERATOR_STAFF.md) · [PostgreSQL 回归](../../../server/platform/backend/operator_staff_postgres_test.go) |
| 运营资源权限及模板 | 对照 Nakama `AddAclTemplate`、`UpdateAclTemplate`、`ListAclTemplates`、`DeleteAclTemplate` 和运营人员权限分配。真实双宿主验证角色上限、读与删分离、同一凭证即时撤权、引用约束和过期修订。React 运营台可配置模板及账号绑定。[权限说明](../OPERATOR_ACCESS.md) · [PostgreSQL 回归](../../../server/platform/backend/operator_acl_postgres_test.go) |
| 房间生命周期插件 | 对照 Colyseus CL-X01/CL-X02。按房间构造和清理实例，支持依赖顺序、准入、重连及动作登记。测试覆盖多房间隔离、循环或动作冲突、异常清理和原席保留。动作状态仍由玩法模拟计算。[Go 接入](../ROOM_PLUGINS.md) · [房间回归](../../../server/platform/core/netcode/room_plugins_test.go) |
| 运营房间检查与只读投影 | 对照 Colyseus CL-X07。双宿主验证同名房间定位、epoch、关房、独立展开权限和宿主失效。展开受截断预算限制，玩法选取字段。农场投影只展示公开地块状态和成熟时间。[检查接口](../ROOM_INSPECTION.md) · [PostgreSQL 回归](../../../server/platform/backend/room_inspection_postgres_test.go) |
| 查看宿主生效配置 | 对照 Nakama `GetConfig`。以明确的字段报告宿主实际监听、配置来源、网络限制、玩法频率及服务启用。双进程验证节点各自生效值和私有参数排除，真实 PostgreSQL 验证读权限与撤权。[宿主配置](../HOST_CONFIGURATION.md) · [权限回归](../../../server/platform/backend/host_config_postgres_test.go) |
| 查看进程与宿主资源 | 对照 Colyseus CL-X06 的 CPU、进程 RSS、物理内存和连接数。两个真实 Windows 进程核验 PID、远端指标和原生计数，UDP 测试核验活跃连接数。[资源接口](../HOST_RESOURCES.md) · [双进程回归](../../../server/scripts/test_postgresql.py) |
| 节点 CPU 采样和房间动作诊断 | 对照 Colyseus CL-X09 和 Nakama CPU pprof。真实双宿主验证从关闭采样的入口定向开启、并发排斥、提前停止、审计失败、权限和 pprof 解析。运营房间检查展示实际登记动作及其载荷长度，C# GNS 验证合法动作和无效载荷回执。[CPU 采样](../HOST_RESOURCES.md#go-cpu-采样) · [动作目录](../ROOM_INSPECTION.md#查看动作目录) |
| 同房双席物理弱网恢复 | 对照 Colyseus CL-I05 的可靠及不可靠发送边界。通过真实 GNS UDP 验证单席下行丢包、延迟、乱序、短断流后的可靠事件与原席续接。另一席保持快照和输入进度。[弱网条件及实测记录](../../network/QUALITY.md#同房双席物理弱网验收) |
| 通用房间负载与资源报告 | 对照 Colyseus CL-X10 至 CL-X12。探索与农场共用真实 GNS 压测入口，核对入房节奏、无效票重试、批量原席恢复与重新发票。JSON 包含各阶段、双向应用流量和宿主、房间及数据库采样，实际容量不足时输出未完成报告。[多场景负载验收](../LOAD_PROFILE.md#通用房间负载报告) |
| 万条目录规模与权威发票 | 对照 Colyseus CL-I01 和 Nakama `MatchList`。真实 PostgreSQL 核对混合可见性、标签执行计划、稳定分页和并发查询下的远端发票。已经无对应运行房间的目录行由同一宿主一次检查，770 房占用刷新按批提交。C# 核对筛选入房取得真实 GNS 权威快照。[目录规模验收](../LOAD_PROFILE.md#房间目录规模验收) |
| 按条件加入已有房 | 对照 Colyseus CL-M04。双宿主核对公开持久房、无合格房、抢最后一席，以及远端已发票但回应丢失后恢复原票。C# 客户端用新接口取得票据并连接远端 GNS 房间。[接口](../BACKEND.md#账号角色和入房) · [跨宿主回归](../../../server/platform/backend/room_join_postgres_test.go) |
| 按 ID 批量查房 | 对照 Colyseus CL-M06。HTTP 和 C# 按请求顺序返回可发现房间。真实双宿主验证重复 ID、私密隔离、子房、已删除房间、过期宿主和批大小限制。[接口](../BACKEND.md#账号角色和入房) · [跨宿主回归](../../../server/platform/backend/room_lookup_postgres_test.go) |
| 存活房间补登大厅目录 | 对照 Colyseus CL-M15。删除大厅发布记录后，原房仍可发票，跨宿主抢占同一角色失败。目录批次恢复列表、筛选、批查和 SSE，原房 ID 和席位不变，关闭或过期的房间不会重新发布。双进程真实 GNS 核对原连接继续收到快照。[多节点房间](../BACKEND.md#多节点房间) · [真实双宿主](../../../server/scripts/postgres_host_failover.py) |
| 从角色附近双向翻阅赛事榜 | 对照 Nakama `ListTournamentRecordsAroundOwner`。双宿主验证同分和大整数、前后页、历史期、公开更正及隐藏成绩。C# 从指定历史实例查询锚点。[赛事协议](../TOURNAMENTS.md#http-和客户端) · [PostgreSQL 回归](../../../server/platform/backend/tournaments_around_postgres_test.go) |
| 按历史操作者筛选运营审计 | 对照 Nakama `ListAuditLogs`、`ListAuditLogsUsers`。双宿主和 Chromium 验证仅 `audit.read` 授权、历史操作者点选、组合条件、详情及使用超过 JavaScript 安全整数的 ID 续页。[审计接口](../BACKEND.md#运营审计) · [PostgreSQL 回归](../../../server/platform/backend/operator_audit_postgres_test.go) |
| 双方独立的私有好友信息 | 对照 Nakama `FriendMetadataUpdate`。双宿主、C# 与归档验收读写归属、准确 JSON 整数、分页及普通运营接口的隐私。解除、屏蔽和重建同一关系不会保留旧对象。[好友协议](../SOCIAL.md#私有好友元数据) · [回归](../../../server/platform/backend/friend_metadata_postgres_test.go) |
| 按对象筛选存档索引 | 对照 Nakama `RegisterStorageIndexFilter`。注册及回填与写入共享 PostgreSQL 定义，回归覆盖批次、运营修改、账号导入、数值精度、权限和回滚。[索引协议](../BACKEND.md#按对象条件进入存档索引) · [回归](../../../server/platform/backend/storage_index_filters_postgres_test.go) |
| 运营渠道订单列表和详情 | 对照 Nakama `GetPurchase`、`ListPurchases`。双宿主与 Chromium 核对渠道和订单号定位、发货记录时间范围、精确金额、跨页权限及停用渠道与注销后的收据保留。[查单协议](../BACKEND.md#运营渠道订单) · [回归](../../../server/platform/backend/operator_purchases_postgres_test.go) |
| 玩家公会筛选目录和资料管理 | 对照 Nakama `ListGroups`、`UpdateGroup`。HTTP 与 C# 验证公开目录、组合筛选、稳定游标和会长、干部的修订写入，Godot 使用目录搜索与继续加载。[公会协议](../GUILDS.md#玩家入口) · [回归](../../../server/platform/backend/guild_directory_postgres_test.go) |
| 按玩法、地区和负载选择宿主 | 对照 Colyseus CL-C11 的选址扩展。真实 PostgreSQL 验证玩法注册、租约、房间和连接用量、CPU 与内存门限、地区偏好及回退。HTTP 匹配测试核对最终票据节点。自定义 Go 策略只能在合格节点中选择。[启动规则](../CONFIGURATION.md#宿主和传输) · [回归](../../../server/platform/backend/host_placement_postgres_test.go) |
| 宿主异常退出后的目录和席位恢复 | 对照 Colyseus CL-I01、CL-I02、CL-I11 的目录清理与转发。两台真实宿主加 GNS 客户端验证生效租约阻止抢占，过期后旧房从订阅移除，两名原玩家使用新票在另一宿主重入。持久房及同创建键在过期后可重新使用。[Windows 双进程回归](../../../server/scripts/postgres_host_failover.py) · [租约事务](../../../server/platform/backend/room_directory_postgres_test.go) |
| 真实代理后的排空及房间宿主故障恢复 | 对照 Colyseus CL-I11。Traefik 共享入口使用宿主就绪检查，已连接大厅继续收 SSE。排空前签发的票可继续接入原 UDP 宿主，强停后原玩家取得新票并连接另一权威端点。认证限流支持按受信代理提供的客户端地址计数。[部署入口](../CONFIGURATION.md#http-入口代理) · [回环联测](../../../server/scripts/postgres_proxy_routes.py) |
| 不可达宿主的 HTTP 响应 | 转发入口在拨号前完整读取有限大小的 JSON 请求体。Windows 回归以分段提交触发目标不可达，核对完整的 `503 host_unavailable`、正常转发的请求内容和超限拒绝。[HTTP 回归](../../../server/platform/backend/http_routing_test.go) · [强停宿主验收](../../../server/scripts/postgres_host_failover.py) |
| 从运营台暂停和恢复新房分配 | Chromium 与两个实际宿主验证地区、资源门限、暂停和恢复，以及现有房间仍由原宿主服务。真实 PostgreSQL 验证只读权限、请求幂等和审计。[运营台](../../admin/README.md) · [权限回归](../../../server/platform/backend/host_placement_postgres_test.go) |
| 独立匹配进程和房间节点 | 对照 Colyseus CL-M01、CL-C11。以两个房间节点和独立匹配节点验证角色、HTTP 路由和续租。强停第一匹配节点后，在两台房间节点记录全员确认，替代匹配节点继续原批次，真实 GNS 验证两席入房。运营台显示角色及相应的排空操作。[拆分部署](../MATCHMAKING.md#集群调度) · [进程验收](../../../server/scripts/postgres_match_roles.py) |
| 房间宿主断供和回补 | 对照 Colyseus CL-M09、CL-C11 及 PM2 的新宿主就绪检查。三个已确认批次在没有合格演武场宿主时保留原票并继续重试，新增真实宿主后为原批次各创建一间房，六席通过 GNS 入场。单轮按配额处理到期续配和新分组。[调度和验收](../MATCHMAKING.md#集群调度) · [进程验收](../../../server/scripts/postgres_match_roles.py) |
| 远端建房迟答时保留原批次和席位 | 对照 Colyseus CL-M09。在真实 HTTP 与 PostgreSQL 上，用一秒父请求预算验证远端提交后迟答、备用宿主提交后原请求才到达。核对最终一个房间和原批次的两张可用票。[迟答回归](../../../server/platform/backend/late_room_rpc_postgres_test.go) |
| 运营跨账号存档管理 | 对照 Nakama 存档读取、列表、集合与索引、条件写删入口。网页走私有对象权限、原始 JSON、索引查询和版本冲突处理。真实双宿主验证跨节点分页、写删幂等、CAS、索引更新、策略保留和脱敏审计。[协议](../DATA.md#运营存档管理) · [双宿主验收](../../../server/scripts/postgres_operator_storage.py) |
| 运营定向与全服持久公告 | 对照 Nakama `SendNotification` 的持久发布。从运营网页发布和查看写入数量。真实双宿主验证幂等、账号时间边界和 SSE 唤醒，Godot 验证已有收件箱内的标题和正文。[公告](../BACKEND.md#运营公告与玩家通知) · [双宿主验收](../../../server/scripts/postgres_announcement_checks.py) |
| 查找和撤回玩家收件箱通知 | 对照 Nakama `GetNotification`、`ListNotifications`、`DeleteNotification`。运营网页按收件账户查看并填写撤回原因。真实 PostgreSQL 验证授权、重复请求、原事件重试和审计失败回滚，双宿主验证已连接玩家收到隐藏更新。[运营接口](../BACKEND.md#运营公告与玩家通知) · [回归](../../../server/platform/backend/operator_notifications_postgres_test.go) |
| 运营独立榜生命周期与当前成绩管理 | 对照 Nakama `GetLeaderboard`、`ListLeaderboards`、`ListLeaderboardRecords`、`DeleteLeaderboard` 和 `DeleteLeaderboardRecord`。网页可建榜、查周期和角色、修正或移除成绩、下架实例。双宿主验证幂等、修订冲突、保留尝试次数、切窗及同名重新建榜。[运营协议](../LEADERBOARDS.md#运营管理) · [回归](../../../server/platform/backend/operator_scoreboards_postgres_test.go) |
| 运营模式胜场与历史赛季 | 对照 Nakama `ListLeaderboardRecords`。运营页面可查累计、历史赛季和指定角色。真实双宿主验证大整数、同分、超过 50 个赛季、游标绑定及运营权限。[接口](../LEADERBOARDS.md#模式胜场) · [回归](../../../server/platform/backend/operator_mode_wins_postgres_test.go) |
| 角色资产对账和运营修复 | 对照 Nakama 钱包流水和运营核对流程。按角色聚合实际余额和流水，对仍可查收据交叉检查。运营台可查角色和账号，管理员按当前修订修复。真实双宿主验证修订过期、证据不足、原流水保留和单次审计。[操作与证据](../BACKEND.md#角色资产对账) · [联测](../../../server/scripts/postgres_operator_audits.py) |
| 赛事榜运营查阅、修正与取消资格 | 赛事目录与成绩分别分页，可查单次或周期实例。赛事开放期间可修正胜场或取消资格。双宿主验证公开排名、报名名额、尝试收据和冠军结算；其他房间与赛季奖励沿用原结算路径。[运营协议](../TOURNAMENTS.md#运营排行管理) · [回归](../../../server/platform/backend/operator_tournament_rank_postgres_test.go) · [双宿主 HTTP](../../../server/scripts/postgres_operator_rankings.py) |
| 更正及隐藏指定历史期的公示成绩 | 独立榜关闭窗和已结算赛事使用相同的权限、修订和审计规则。真实 PostgreSQL 双宿主验证请求重放、邻近周期隔离、分页与玩家榜重新排名，延迟结算回调、原胜场、冠军及奖励均保留。[双宿主验收](../../../server/scripts/postgres_operator_rankings.py) · [延迟结算回调](../../../server/platform/backend/leaderboards_resets_postgres_test.go) |
| 按频道审核与撤回聊天消息 | 对照 Nakama `ListChannelMessages`、`DeleteChannelMessages`。运营网页可筛选、向前后翻页、按 ID 或 UTC 区间撤回；私聊独立授权。双宿主验证游标绑定、撤回收据及玩家实时更新。[运营协议](../BACKEND.md#运营聊天审核) · [双宿主验收](../../../server/scripts/postgres_operator_chat.py) |
| 公会目录、成员治理及解散 | 对照 Nakama 运营公会与成员接口。React 运营台支持查找、反查、编辑、调配成员、转让、导出和解散。双宿主验证容量、通知、幂等、成员角色和原频道连接关闭。[公会协议](../GUILDS.md) · [双宿主验收](../../../server/scripts/postgres_operator_guilds.py) |
| 公会加入申请和审批 | 对照 Nakama `JoinGroup` 的待审批成员及 `AddGroupUsers` 的运营入口。Godot 与 C# SDK 支持申请、撤回、审阅和审批，运营网页可代提交并审批。双宿主验证分页、并发末席、通知、聊天室权限和幂等审计。[申请协议](../GUILDS.md#申请和审批) · [真机验收](../../../server/scripts/postgres_guild_applications.py) |
| 公会批量代提交和审批 | 对照 Nakama `AddGroupUsers`，公会管理者可批量审批，运营台可批量代提交或审批。验证整个批次在容量不足或状态冲突时回滚，跨宿主重试保留原收据。[申请协议](../GUILDS.md#申请和审批) · [双宿主验收](../../../server/scripts/postgres_guild_moderation.py) |
| 公会级限时和永久禁入 | 对照 Nakama `BanGroupUsers`。公会和运营管理者可按权限设置和解除。双宿主验证原席位及频道连接撤销、邀请和申请失效、各入会入口被阻止，以及到期后恢复正常加入。[禁入协议](../GUILDS.md#公会禁入) · [双宿主验收](../../../server/scripts/postgres_guild_moderation.py) |
| 好友关系分页、二度推荐与批量操作 | 对照 Nakama `ListFriends`、`ListFriendsOfFriends`、`AddFriends`、`DeleteFriends`、`BlockFriends`。PostgreSQL 验证 146 条申请、关系隐私、重复候选与整批回滚。Godot 和 C# SDK 支持分页和批量操作。[协议](../SOCIAL.md#玩家接口) · [关系回归](../../../server/platform/backend/social_directory_postgres_test.go) · [写入回归](../../../server/platform/backend/social_batches_postgres_test.go) |
| 运营账号目录、社交关系与客服备注 | 对照 Nakama `ListAccounts`、`GetFriends`、`DeleteFriend` 和账号备注。React 运营台支持账号续页、按权限查登录标识、解除好友和处理备注。双宿主验证字段隔离、幂等审计和原私聊连接关闭。[运营协议](../SOCIAL.md#运营账号和社交关系) · [双宿主验收](../../../server/scripts/postgres_operator_accounts.py) |
| 状态依赖的可靠事件 | 对照 Colyseus CL-R22 的 `afterNextPatch`。真实 GNS 双客户端暂停跨区记录分片，确认开门状态完整提交后才收到一次效果。离区撤销待发效果，重连从基线继续，即时事件和回执保持推进。共耕农场使用同一路径更新播种和收获提示。[顺序协议](../../network/PROTOCOL.md#状态和效果的顺序) · [跨区验收](../../../server/game/native/regional_udp_windows_test.go) |
| 原席位自动重连 | 对照 Colyseus CL-S07。C# SDK 和 Godot 使用有限退避恢复存活房间的原席位。真实 GNS 验证断流、回执去重、动作过期和输入续号，以及主动取消、预算耗尽、席位过期和旧连接被替换。[协议](../../network/PROTOCOL.md#自动重连原席位) · [双端验收](../../../server/game/native/reconnect_udp_windows_test.go) |
| 定向可靠房间事件 | 对照 Colyseus CL-R21 与 Nakama `BroadcastMessage` 的可靠发送。真实 GNS 同区三席验证单播、排除、广播、空名单和私有二进制载荷，同一事件保留原始帧索引。定向事件可等个人记录提交，重连从当前状态开始。[收件协议](../../network/PROTOCOL.md#房间事件收件人) · [双端验收](../../../server/game/native/targeted_events_udp_windows_test.go) |
| 可靠玩法记录的发布节奏 | 对照 Colyseus CL-R19。启动 JSON 可按模式设定周期或手动发布。两个真实宿主分别报告实际启动频率。真实 GNS 和 C# SDK 验证手动发布、恢复自动发布、暂停期间的基线和持续快照，以及回执、即时事件和记录依赖事件的交付顺序。[发布协议](../../network/PROTOCOL.md#记录发布节奏) · [双端验收](../../../server/game/native/record_cadence_udp_windows_test.go) |
| 可丢弃的瞬时房间事件 | 对照 Nakama `BroadcastMessage` 与 `BroadcastMessageDeferred` 的可靠参数。真实 GNS 双席验证同 tick 三类事件、接收者与区域筛选、故意丢失一批、重复及旧包，以及原席重连。测试核对事件保留原始帧索引，快照、动作回执和可靠记录继续推进。平台回归验证最新批次覆盖、编码上限和录像校验。[事件协议](../../network/PROTOCOL.md#可丢弃的房间事件) · [双端验收](../../../server/game/native/event_delivery_udp_windows_test.go) |
| 可丢弃字段的声明与周期投影 | 对照 Colyseus CL-R23。真实 GNS 双席验证丢弃最后一次变化后由后续绝对值补齐、跨区移除和重入、同值重建、较新 tick 的旧版本过滤、按实际采样 tick 插值及原席重连。双宿主验证继承与独立周期。平台回归覆盖分片和有界轮转。[Schema](../../network/STATE_SCHEMA.md#可丢弃字段) · [双端验收](../../../server/game/native/record_projection_udp_windows_test.go) |
| 大型角色快照的不可靠投递 | 平台以完整快照为单位替换待发队列，编码后超过 16 KiB 的快照分片发送。真实 GNS 双席验证超限角色、丢片期间保持完整旧视图和可靠回执、乱序及重复分片、AOI 移除、回到小快照与原席重连。Go 测试校验编码上限、整组覆盖和遇到拥塞后放弃余片。[协议](../../network/PROTOCOL.md#大型角色快照) · [双端验收](../../../server/game/native/large_snapshot_udp_windows_test.go) |
| 预测实体配对及表现事件去重 | 对照 Colyseus CL-S09、CL-S10。真实 GNS 双席验证动作与固定步序号隔离、同一输入的多个输出、回执与快照或事件不同顺序、重演、记录屏障、拒绝与原席重连。匹配同一个表现句柄，权威事件继续完整交付。[协议](../../network/PROTOCOL.md#配对预测实体与表现事件) · [双端验收](../../../server/game/native/prediction_udp_windows_test.go) |
| 玩家与宿主自定义事件 | 对照 Nakama `Event`、`RegisterEvent` 和玩家事件前后置钩子。真实 PostgreSQL 与 HTTP 验证当前凭证、事件来源、前置拒绝、过载及回调隔离，C# SDK 提供上报入口。交付使用宿主内有界异步队列。[事件协议](../PLATFORM_EVENTS.md) · [回归](../../../server/platform/backend/platform_events_test.go) |

## 覆盖边界

用两个仓库的固定 Git 对象反查了上述 RPC、实时字段和核心方法。每个入口都对应到明细，登记集合没有漏项或重名。后续更新上游版本时，应重新比较源码和明细中的入口名称，再核对新增行为、调用权限和失败语义。

Colyseus 核对包括工作区和嵌套包、`@colyseus/schema` 5.0.51 及 `better-call` 的锁定子模块源码。Nakama 核对包括 JavaScript、Lua 和 Go 的公开导出、服务端配置、身份和商店适配器。商业产品和云服务以可见的固定版本开源源码为证。真实商户和原生发行平台按发行目标验收。浏览器实时入房和嵌入式脚本宿主的条目用于记录上游行为。[依赖与发行范围](COLYSEUS_INFRASTRUCTURE.md#固定版本包含哪些包) · [渠道明细](NAKAMA_PROVIDERS.md)

| 上游分支行为 | 当前产品的采用条件 |
| --- | --- |
| 逐席手动设置重连窗口、把容量和可发现性放进同次目录更新 | 容量、准入、期限和可发现性已支持同次提交，使用同一回执和目录修订。故障后管理员可接手或取消。可信玩法可逐席选择重连保留及提前结束策略。[组合修改接口](../BACKEND.md#账号角色和入房) · [重连协议](../../network/PROTOCOL.md#自动重连原席位) |
| 动态注册玩法、替换 Schema 编码与多个目录驱动 | 当前通过 Go 启动注册和滚动部署发布玩法。原生实时通路采用 GNS、v1 Protobuf 和按视图发布记录，目录与租约由 PostgreSQL 持久化，Redis 按配置提供唤醒。 |
| 每次签发自定义身份令牌的变量与过期时间、按任意设备查账号 | 当前账号和会话由同一平台签发、刷新和撤销，扩展用具名操作和房间准入参数传递领域上下文。附加认证供应商或签发方随发行渠道登记。 |
| 随机抽取玩家与公会、一个账号同时加入多个公会 | 当前社交入口提供按名字或 ID 查找、好友推荐及按条件发现公会。每个账号只有一个公会，玩家活动和在线可见性遵循平台隐私规则。 |
| 宿主崩溃恢复活跃原生战斗 | 已用签名 GNS 和两个 C# 客户端验证演练房从持久检查点恢复原房与原席，结算继续提交。远征通过持久交接与已存位置安全重入。其他玩法的检查点与接管分别验收。[故障恢复复核](INFRASTRUCTURE_REVIEW.md#astra-的现状) |
