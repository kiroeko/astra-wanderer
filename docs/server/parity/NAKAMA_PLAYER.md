# Nakama 玩家与实时入口明细

对照 Nakama `e33f5e72c6fe82c45dc62a7a7bcee28a6647378e` 和 Astra `7b8f1eaeb0dd25d0804f443e6aeef7532004aeb7`。本页登记玩家服务 `Nakama` 的 **90 个 RPC**和 `Envelope.message` 的 **50 个字段**，包括客户端请求、响应和服务器推送。上游的 HTTP 映射、gRPC 与适用的实时包装可对应同一项平台行为。比较依据是调用方可以观察到的行为。状态是在固定提交中静态核对得到，验收栏描述待补的行为。[玩家协议][up-api] · [实时协议][up-rt] · [实时请求分发][up-pipeline] · [总表](../CAPABILITIES.md)

**已有**代表已找到对应入口及核心行为。**部分**代表已有入口覆盖其中一些行为。**缺失**代表当前未找到对应入口。**按需**标记特定商店、身份渠道或转发模式。**从属**标记随另一项请求或订阅交付的响应、通知。**待核**保留给证据不足的条目。

## 玩家 RPC

### 账号、会话和身份提供方

| Nakama RPC | 状态 | Astra 当前入口 | 补齐或验收 |
| --- | --- | --- | --- |
| `GetAccount` | 部分 | [GET /v1/accounts/me][accounts] 返回会话中的账号资料。 | 如需完整玩家视图，分别核对自有设备、绑定身份及资料字段的可见性。 |
| `UpdateAccount` | 部分 | 玩家可通过 HTTP 和 C# SDK 修改本人公开显示名。 | 双宿主验证长度、同名、旧修订冲突与原会话继续可用。玩法自定义公开资料使用存档集合。[玩家资料](../ACCOUNTS.md#公开资料编辑) |
| `DeleteAccount` | 等价 | 玩家用当前会话和原凭据提交永久删除，凭私有回执查进度。 | 跨宿主验证旧会话撤销、GNS 房间清理及后台结案。账号自助导出使用同一归属检查。[接口和清理范围](../ACCOUNTS.md#自助导出与删除) |
| `GetUsers` | 已有 | [社交接口](../SOCIAL.md#玩家接口)支持按昵称搜索和按账号 ID 批量查询公开资料。登录用户名和第三方账号按私有身份处理。 | 跨宿主验证双向屏蔽、公开字段、缺失记录、顺序及批量上限。[回归](../../../server/platform/backend/social_directory_postgres_test.go) |
| `SessionRefresh` | 部分 | [POST /v1/sessions/refresh][accounts] 轮换访问和刷新凭证。 | Nakama 可随刷新保留或换入会话变量。验收变量作用域、旧凭证和并发刷新。[上游刷新][up-session] |
| `SessionLogout` | 部分 | [DELETE /v1/sessions/current][accounts] 撤销当前会话。 | 核对请求携带指定访问或刷新凭证时的定向撤销、凭证归属和重复登出。[上游登出][up-logout] |
| `AuthenticateEmail` | 已有 | [POST /v1/accounts 与 POST /v1/sessions][accounts]分开创建、登录，均有并发保护。 | 创建与登录可保持两个 HTTP 入口。 |
| `Authenticate` | 部分 | [渠道会话入口][identity]和 `PlatformVerifier` 按提供方选择。 | 验收渠道可注册，以及渠道首次登录按产品规则创建或绑定账号。Astra 当前要求已绑定。 |
| `AuthenticateSteam` | 部分 | [SteamVerifier][steam] 校验本应用票据，经 [渠道会话入口][identity]登录已绑定账号。 | 验证可选首次创号，用户身份冲突和回滚。好友导入见独立条目。 |
| `AuthenticateApple` | 按需 | [渠道验证接口][identity]可接入。 | 按发行渠道接入 Apple 身份验证。 |
| `AuthenticateCustom` | 按需 | [渠道验证接口][identity]可接入。 | 注册自有身份渠道并验证稳定 ID 归属。 |
| `AuthenticateDevice` | 等价 | 可选游客入口凭客户端随机密钥创建或恢复同一账号，真实双宿主验证并发与恢复。 | 转正后旧密钥失效，换机可用正式账号凭据。[游客登录](../ACCOUNTS.md#游客登录和转正) |
| `AuthenticateFacebook` | 按需 | [渠道验证接口][identity]可接入。 | 按发行渠道接入 Facebook 账户验证。 |
| `AuthenticateFacebookInstantGame` | 按需 | [渠道验证接口][identity]可接入。 | Instant Games 使用单独的渠道验证和归属约束。 |
| `AuthenticateGameCenter` | 按需 | [渠道验证接口][identity]可接入。 | 按发行渠道接入 Game Center 签名身份。 |
| `AuthenticateGoogle` | 按需 | [渠道验证接口][identity]可接入。 | 按发行渠道接入 Google 身份验证。 |
| `Link` | 已有 | [PUT /v1/platforms/{provider}/identity][identity]绑定渠道身份，拒绝绑定到其他账号的同一身份。 | 现有提供方的归属和重复绑定语义可复用。 |
| `LinkSteam` | 从属 | [渠道绑定][identity]使用 [SteamVerifier][steam]。 | 与 `Link` 一起验收。好友导入独立验收。 |
| `LinkEmail` | 等价 | 游客凭当前游戏会话和原密钥绑定邮箱与密码。双宿主验证原账号、角色、资产、冲突与重试。 | 可配置邮箱验证作为独立步骤。[转正与验证](../ACCOUNTS.md) |
| `LinkApple` | 按需 | [渠道绑定][identity]。 | Apple 验证器与账号归属见对应认证入口。 |
| `LinkCustom` | 按需 | [渠道绑定][identity]。 | 自有身份渠道与 `AuthenticateCustom` 联验。 |
| `LinkDevice` | 部分 | 游客使用一条可跨宿主恢复的密钥。 | 上游可为正式账号绑定多个设备标识，该场景继续按客户端产品需求核对。[游客登录](../ACCOUNTS.md#游客登录和转正) |
| `LinkFacebook` | 按需 | [渠道绑定][identity]。 | 与 Facebook 认证联验。好友导入独立覆盖。 |
| `LinkFacebookInstantGame` | 按需 | [渠道绑定][identity]。 | 与 Instant Games 认证联验。 |
| `LinkGameCenter` | 按需 | [渠道绑定][identity]。 | 与 Game Center 认证联验。 |
| `LinkGoogle` | 按需 | [渠道绑定][identity]。 | 与 Google 认证联验。 |
| `Unlink` | 已有 | [DELETE /v1/platforms/{provider}/identity][identity]解绑并撤销该渠道会话。 | Astra 本地邮箱登录保留。 |
| `UnlinkSteam` | 从属 | [渠道解绑][identity]接受 Steam。 | 关联会话撤销与 `Unlink` 联验。 |
| `UnlinkEmail` | 缺失 | [密码找回][reset]保留原邮箱登录。 | 提供了可替代登录方式后再允许解除邮箱凭证。验收最后一种凭证保护。 |
| `UnlinkApple` | 按需 | [渠道解绑][identity]。 | 随 Apple 认证与绑定验收。 |
| `UnlinkCustom` | 按需 | [渠道解绑][identity]。 | 随自有身份渠道验收。 |
| `UnlinkDevice` | 部分 | 转正事务退役游客凭据并撤销其他游戏会话。 | 若引入独立的多设备绑定，再验逐设备撤销与替代登录方式。[游客转正](../ACCOUNTS.md#游客登录和转正) |
| `UnlinkFacebook` | 按需 | [渠道解绑][identity]。 | 随 Facebook 认证与绑定验收。 |
| `UnlinkFacebookInstantGame` | 按需 | [渠道解绑][identity]。 | 随 Instant Games 认证与绑定验收。 |
| `UnlinkGameCenter` | 按需 | [渠道解绑][identity]。 | 随 Game Center 认证与绑定验收。 |
| `UnlinkGoogle` | 按需 | [渠道解绑][identity]。 | 随 Google 认证与绑定验收。 |

### 好友、群组、频道和通知

| Nakama RPC | 状态 | Astra 当前入口 | 补齐或验收 |
| --- | --- | --- | --- |
| `AddFriends` | 已有 | [好友批量申请](../SOCIAL.md#玩家接口)可在同一事务发送一批。接受入站申请使用独立操作。 | 双宿主验收屏蔽、重复 ID、容量冲突和通知去重。 |
| `DeleteFriends` | 已有 | [好友批量解除](../SOCIAL.md#玩家接口)移除双向好友关系、申请和关注。解除屏蔽使用单独操作。 | 验证重试、事务回滚和旧私聊失权。 |
| `BlockFriends` | 已有 | [批量屏蔽](../SOCIAL.md#玩家接口)设置单向屏蔽，并清理双向好友和申请。 | 验证批量上限、双向关注撤销、屏蔽方向和私聊失权。 |
| `ListFriends` | 部分 | [好友关系分页](../SOCIAL.md#玩家接口)分别查询好友、收到或发出的申请和本人屏蔽名单，返回关系时间及适用的申请 ID。 | 已验收 146 条入站申请跨页。自定义关系元数据由 Nakama 扩展写入，另随扩展能力登记。 |
| `ListFriendsOfFriends` | 已有 | [二度好友推荐](../SOCIAL.md#玩家接口)按账号去重，排除本人、好友、互有申请或屏蔽和封禁账号。 | 双宿主验收稳定续页，推荐仅提供账号 ID 和昵称。 |
| `ImportFacebookFriends` | 按需 | [好友关系层][social]可供导入程序使用。 | 发行需要时核对渠道授权、重复导入与屏蔽优先。 |
| `ImportSteamFriends` | 按需 | [Steam 身份][steam]和 [好友关系层][social]已接通各自流程。 | 核对获授权的好友映射、未绑定好友以及重复导入。 |
| `CreateGroup` | 部分 | [POST /v1/guilds][guilds] 创建具名公会，可开放或邀请加入。 | 外部头像、描述、语言、附加元数据及容量策略分别定义。 |
| `DeleteGroup` | 已有 | [DELETE /v1/guilds/{guild}][guilds] 由会长解散公会。 | 检查账号权限和成员的公会频道访问。 |
| `AddGroupUsers` | 部分 | 会长和干部可分页查询并原子批量批准或拒绝申请，并能发送加入邀请。[申请协议](../GUILDS.md#申请和审批) | 玩家邀请或申请后加入，运营另有批量直接加入入口。 |
| `BanGroupUsers` | 已有 | 会长和干部可按层级批量禁止加入指定公会，并支持到期与解除。[公会禁入](../GUILDS.md#公会禁入) | 验证成员和原聊天连接撤销、邀请及待审申请失效、各入口拒绝和到期可重入。 |
| `JoinGroup` | 已有 | [公会加入和申请](../GUILDS.md#申请和审批)支持开放加入、接受邀请和主动申请。待处理记录单独分页，可撤回，批准前没有成员权限。 | 双宿主与 C# SDK 验证申请、容量、审批、通知与成员权限。 |
| `KickGroupUsers` | 部分 | [PATCH/DELETE 公会成员][guilds]可按角色检查后移除单个成员。 | 批量踢人时验权限边界、原频道立即失权及重加入政策。 |
| `LeaveGroup` | 部分 | [DELETE 公会成员][guilds]允许普通成员自退。 | 定义末名管理员、会长转让及可能解散的规则。 |
| `ListGroups` | 已有 | HTTP、C# 和现有大厅支持带筛选的公会目录。 | 双宿主验证名称、完整 ID、语言、当前人数、加入方式和游标绑定。[公会协议](../GUILDS.md#玩家入口) · [回归](../../../server/platform/backend/guild_directory_postgres_test.go) |
| `ListGroupUsers` | 部分 | [GET /v1/guilds/current][guilds]含本公会成员。 | 核对指定公会、按成员状态过滤和分页的查阅权限。 |
| `ListUserGroups` | 部分 | [GET /v1/guilds/current][guilds]只获取当前用户的公会。 | 多公会及按指定用户查公开成员关系需独立验收。 |
| `PromoteGroupUsers` | 部分 | [公会成员更新][guilds]可由会长提升一名成员为干部。 | 批量、分级提升及所有权转移单独验收。 |
| `DemoteGroupUsers` | 部分 | [公会成员更新][guilds]可由会长将干部降为成员。 | 批量降级及最后管理员保护单独验收。 |
| `UpdateGroup` | 已有 | 会长及干部可修改名称、简介、语言、头像和加入规则，使用字符串 `revision`。 | 双宿主验证编辑权限、陈旧修订、申请与开放加入、生效后的目录和运营私有字段保留。[公会协议](../GUILDS.md#玩家入口) · [回归](../../../server/platform/backend/guild_directory_postgres_test.go) |
| `ListChannelMessages` | 部分 | [聊天历史][chat]支持最近 50 条及 `after` 补读。 | 双向游标、上一页和下一页、按频道绑定恢复游标。[上游历史][up-chat] |
| `ListNotifications` | 已有 | [通知列表][social]可按 `after` 追加读取，支持未读筛选和标已读。 | 断线后按上次序号补读。 |
| `DeleteNotifications` | 缺失 | [通知入口][social]只支持标已读。 | 支持收件人删除指定通知，测试跨账号拒绝、重复删除和查询一致性。 |

### 房间、匹配、存储和扩展

| Nakama RPC | 状态 | Astra 当前入口 | 补齐或验收 |
| --- | --- | --- | --- |
| `ListMatches` | 部分 | [GET /v1/rooms][rooms]采用[房间目录筛选][room-search]按模式、空位、标签等值和排序查询。 | 复杂标签表达式及运行中更新标签需各自验收。跨宿主旧标签消失，新标签可查。[上游标签更新][up-label] |
| `GetMatchmakerStats` | 部分 | 玩家可查各模式的匿名队列规模和最久等待，运营可查按处理节点的近期匹配等待与取消分布。双宿主验证可见范围。 | 上游玩家接口还会给出最近完成时间样本。Astra 将完成统计用于运营队列诊断。[队列报告](../MATCHMAKING.md#队列监控) |
| `ListParties` | 部分 | [GET /v1/parties/current][parties]返回本人队伍。 | 可发现队伍的标签、人数过滤及分页，邀请制队伍仍由策略控制可见性。 |
| `Healthcheck` | 已有 | [GET /healthz 与 GET /readyz][health] 分别表示进程可响应与可接纳业务。 | 排空或数据库不通时 readiness 降级。 |
| `ListStorageObjects` | 部分 | [GET /v1/storage/{collection}][storage]按已注册集合、授权所有者和键游标分页。 | 按对象访问权限过滤，并覆盖服务端全局对象列表。 |
| `ReadStorageObjects` | 部分 | [GET /v1/storage/{collection}/{key}][storage]读一个对象。 | 多集合、多所有者的授权批读，明确缺失项和无权项表示。 |
| `WriteStorageObjects` | 部分 | [PUT 单对象][storage]有修订检查，事务同时更新查询索引。 | 批写原子回滚，测试批内重复键、新增与更新混合及一项版本冲突。 |
| `DeleteStorageObjects` | 部分 | [DELETE 单对象][storage]按所有者及修订号删除。 | 批内最后一项权限或修订失败时，所有已尝试删除的对象与索引都保留。 |
| `Event` | 基线缺失，已补 | 已认证玩家通过 `POST /v1/events` 上报带属性的通用事件，SDK 提供 `SubmitEventAsync`。 | 两账号分别到达已注册的 Go 消费端，前置拒绝与队列繁忙各有独立的返回值。[自定义平台事件](../PLATFORM_EVENTS.md) |
| `RpcFunc` | 已有 | [具名 HTTP RPC](../OPERATIONS.md)和 C# SDK 按名调用有权限的业务函数。 | 验证真实两种玩法、输入契约、超时及调用结果。非房间实时 RPC 另见 `rpc`。 |

### 榜单、赛事、购买和订阅

| Nakama RPC | 状态 | Astra 当前入口 | 补齐或验收 |
| --- | --- | --- | --- |
| `ListLeaderboardRecords` | 已有 | 胜场榜和通用分数榜可分页，也可为多个角色同时查公开成绩。[批查](../LEADERBOARDS.md) | 双宿主验证独立榜的分数、副分、升降序、赛季隔离及同分后的绝对名次。 |
| `ListLeaderboardRecordsAroundOwner` | 已有 | [胜场榜][board]和[通用分数榜](../LEADERBOARDS.md)均能按角色定位附近成绩。 | 已验收榜首、榜尾、无记录及同分排序。 |
| `WriteLeaderboardRecord` | 部分 | [权威结算][reward]按胜场写榜。 | 支持受权分数提交、最大值/最小值/设置/累加策略及副分。 |
| `DeleteLeaderboardRecord` | 缺失 | [榜单][board]提供读取及赛季管理。 | 移除授权范围内的单条成绩并重排，测试重复删除和跨赛季隔离。[上游榜单删除][up-board] |
| `ListTournaments` | 已有 | [赛事目录](../TOURNAMENTS.md#http-和客户端)按玩法和日期过滤，可从另一宿主继续分页。 | 双宿主验证旧赛期续页和查询条件绑定。 |
| `JoinTournament` | 已有 | [POST /v1/tournaments/{id}/entries][event] 对拥有的角色幂等报名，到期拒绝。 | 容量、周期和可参加资格单独作为赛事规则验收。 |
| `ListTournamentRecords` | 已有 | [赛事榜单](../TOURNAMENTS.md#http-和客户端)可从榜首分页，也可批量读取指定赛期的角色成绩。 | 双宿主验收绝对名次、大整数、隐藏成绩、历史实例和失效游标。 |
| `ListTournamentRecordsAroundOwner` | 已有 | HTTP 与 C# 按赛事实例和角色读附近名次，返回两个方向的游标。[赛事协议](../TOURNAMENTS.md#http-和客户端) | 双宿主核对历史实例隔离、同分次序、绝对名次、前后翻页和隐藏成绩。[回归](../../../server/platform/backend/tournaments_around_postgres_test.go) |
| `WriteTournamentRecord` | 部分 | [权威结算][reward]为符合赛程和报名时间的角色增加胜场。 | 独立受权成绩提交、分数操作、次数上限和指定周期。 |
| `DeleteTournamentRecord` | 缺失 | [赛事入口][event]能报名和读结果。 | 校验删除权限、周期和排名更新，明确已发奖后的规则。[上游赛事删除][up-event] |
| `ValidatePurchase` | 部分 | [渠道购买入口][identity]校验订单并幂等发货，已接 Steam。 | 通用购买验证语义可复用，其他商店凭证适配和退款需各自验收。 |
| `ValidateSubscription` | 缺失 | [购买接口][identity]处理单笔订单。 | 订阅独立记录周期、状态和权益，续订/取消/退款的乱序回调验幂等。 |
| `GetSubscription` | 缺失 | [渠道购买入口][identity]无对应订阅读接口。 | 校验订阅归属，返回有效期及权益状态。 |
| `ListSubscriptions` | 缺失 | [渠道购买入口][identity]无订阅列表。 | 按登录人分页，覆盖有效、取消及到期状态。 |
| `ValidatePurchaseApple` | 按需 | [渠道购买接口][identity]提供订单验证边界。 | 接入 Apple 商店购买验证与补发。 |
| `ValidateSubscriptionApple` | 按需 | 依赖通用订阅记录和权益更新。 | 按 Apple 交易链核验并消费订阅状态。 |
| `ValidatePurchaseGoogle` | 按需 | [渠道购买接口][identity]提供订单验证边界。 | 接入 Google Play 购买验证与补发。 |
| `ValidateSubscriptionGoogle` | 按需 | 依赖通用订阅记录和权益更新。 | 按 Google Play 订阅凭证和通知核验状态。 |
| `ValidatePurchaseHuawei` | 按需 | [渠道购买接口][identity]提供订单验证边界。 | 接入华为商店购买验证与补发。 |
| `ValidatePurchaseFacebookInstant` | 按需 | [渠道购买接口][identity]提供订单验证边界。 | 接入 Instant Games 购买验证与补发。 |
| `ValidatePurchaseSamsung` | 按需 | [渠道购买接口][identity]提供订单验证边界。 | 接入三星商店购买验证与补发。 |

## 实时消息

方向标记依据 [Nakama 实时分发][up-pipeline]。有些消息只承载其他操作的响应或推送。对照可以采用 Astra 的 GNS、HTTP 或 SSE，按观察到的权限、时序和交付语义验收。

### 频道、错误和房间

| Nakama 字段 | 状态 | 方向 | Astra 当前入口与验收 |
| --- | --- | --- | --- |
| `channel` | 从属 | 响应 | 随 `channel_join` 验收频道标识、本人及可见成员的初始快照。 |
| `channel_join` | 等价 | 请求 | 可向指定已授权频道打开独立 SSE，得到本人信息和当前可见成员，并支持隐藏观看。同一会话可以跨宿主接管。[频道成员流](../SOCIAL.md#聊天频道成员流) |
| `channel_leave` | 等价 | 请求 | 关闭该频道的独立流，其他订阅继续运行。已验证离开、租约到期和权限撤销。[频道成员流](../SOCIAL.md#聊天频道成员流) |
| `channel_message` | 部分 | 推送 | [SSE][live]提示聊天变更，客户端通过[消息历史][chat]取数据。缺完整内容推送、临时消息以及事件顺序约定。 |
| `channel_message_ack` | 从属 | 响应 | [HTTP 发送响应][social]返回已保存消息。随发送、编辑、撤回验收稳定消息 ID 和重试去重。 |
| `channel_message_send` | 部分 | 请求 | [POST /v1/chat/{scope}/{channel}][social]发送持久消息并去重。缺临时消息的保留政策。 |
| `channel_message_update` | 缺失 | 请求 | [聊天][social]有发送和历史。作者编辑同一消息时需验证归属、更新时间及对原授权观察者的通知。 |
| `channel_message_remove` | 部分 | 请求 | [运营路由][operators]可删消息。缺作者撤回及对原授权观察者的删除信号。 |
| `channel_presence_event` | 等价 | 推送 | 向有资格的参与者发送可见成员的加入和离开。真实 PostgreSQL 验证五类频道的授权边界，房间通过 GNS 连接验收。[名单事件](../SOCIAL.md#聊天频道成员流) |
| `error` | 从属 | 响应或推送 | [UDP Failure、ActionResult][wire]及 [HTTP 错误映射][http-ext]表达固定协议失败。通用业务调用错误随 `rpc` 对照。 |
| `match` | 从属 | 响应 | [HTTP RoomView 和 UDP Welcome][rooms]分别提供目录信息及权威基线。随 `match_create` 和 `match_join` 验收初始可见状态。 |
| `match_create` | 按需 | 请求 | [POST /v1/rooms][rooms]可按注册模式创建权威房。上游该消息可由客户端创建转发房，这一模式依产品目标选择。 |
| `match_data` | 已有 | 推送 | 房间可把玩法字节投递给指定席位或经筛选的全房，并逐事件选择可靠或可丢弃交付。真实 UDP 验证两种交付同 tick 共存、独立去重及接收者范围。[房间事件](../../network/PROTOCOL.md#可丢弃的房间事件) |
| `match_data_send` | 部分 | 请求 | [Action、InputBatch][wire]可向权威房提交输入或命令。缺对载荷类型登记处理器及相关请求语义。转发型模式按需。 |
| `match_join` | 已有 | 请求 | [预留票据][rooms]加 [UDP Join][room-step]，通过席位与所有权检查，支持恢复。座位票需验一次使用、过期与跨宿主定位。 |
| `match_leave` | 已有 | 请求 | [DELETE /v1/rooms/{room}/members/{character}][rooms]离房并释放席位。显式离房与掉线保席分别验收。 |
| `match_presence_event` | 部分 | 推送 | [占用查询、席位及快照][room-step]提供当前视图。缺公开的有序成员加入/退出事件。Actor 可见性不能代替房间成员事件。 |

### 匹配、通知、状态、通用消息和心跳

| Nakama 字段 | 状态 | 方向 | Astra 当前入口与验收 |
| --- | --- | --- | --- |
| `matchmaker_add` | 部分 | 请求 | [POST /v1/matchmaking][parties]接受人数、区服、等级与声明过的数值过滤。[当前匹配条件][matchmaker]需扩展查询表达式、人数倍数及解耦匹配策略。 |
| `matchmaker_matched` | 从属 | 推送 | [SSE 匹配变更][live]后读取本人结果和个人入场票。随提交验收多人全部分配成功才提交，以及授权隔离。 |
| `matchmaker_remove` | 部分 | 请求 | [DELETE /v1/matchmaking/current][parties]取消本人当前票据。上游按票撤销，验收旧取消请求不可取消重排后的新票。 |
| `matchmaker_ticket` | 从属 | 响应 | [匹配提交响应][parties]返回本人票据状态和到期时间。随 `matchmaker_add` 验收。 |
| `notifications` | 部分 | 推送 | [持久收件箱][social]配合 [SSE 变更][live]。缺通用在线临时通知、批量发件和整组推送载荷。 |
| `rpc` | 部分 | 双向 | [具名 HTTP RPC](../OPERATIONS.md)可调用服务操作，[UDP 动作回执][wire]覆盖房间权威动作。GNS 通用具名调用的并发关联与超时待单独核对。 |
| `status` | 从属 | 响应 | 随 `status_follow` 验收首次订阅的人及会话状态快照。[当前好友列表][social-profile]可读取基础在线。 |
| `status_follow` | 缺失 | 请求 | [好友查询][social-profile]能轮询基础在线。缺随账号/状态集合建立的明确订阅和初始快照。 |
| `status_presence_event` | 从属 | 推送 | 随 `status_follow` 验收获授权的增量、掉线清理及被屏蔽者即时停止接收。 |
| `status_unfollow` | 缺失 | 请求 | [SSE][live]按连接撤订固定主题。缺按用户取消状态订阅并停止后续推送。 |
| `status_update` | 部分 | 请求 | [POST /v1/presence][parties]更新基础在线时间。缺具名可见状态文本及订阅者通知。 |
| `stream_data` | 等价 | 推送 | [通用实时流](../REALTIME_STREAMS.md)支持广播或定向发送文本与二进制，分别提供短期可靠补读和最新值合并。 |
| `stream_presence_event` | 等价 | 推送 | [通用实时流](../REALTIME_STREAMS.md)以游戏会话维护名册快照，支持隐藏订户、明确离开、租约及同会话接管。 |
| `ping` | 已有 | 请求 | [UDP Ping 与 Pong][wire]由客户端探测并估算时钟。GNS 和 SSE 也保活。 |
| `pong` | 从属 | 响应或被动接收 | [房间心跳处理][room-step] 回送请求 nonce 与服务端 tick，随 `ping` 验收。Nakama 接收客户端同名消息时无需执行业务。 |

### 队伍

| Nakama 字段 | 状态 | 方向 | Astra 当前入口与验收 |
| --- | --- | --- | --- |
| `party` | 从属 | 响应 | [创建或读当前队伍][parties]返回成员及队长，随创建/加入验收初始视图。 |
| `party_create` | 部分 | 请求 | [POST /v1/parties][parties] 按人数上限创建邀请制队伍。缺创建时设置开放性、标签、目录可见性。 |
| `party_join` | 部分 | 请求 | [接受邀请][parties]后加入。缺开放队直接加入，以及未获邀请的玩家主动递交请求。 |
| `party_leave` | 已有 | 请求 | [DELETE /v1/parties/{party}/members/me][parties]离队，并在队长离开时继任。 |
| `party_promote` | 缺失 | 请求 | [离队后的自动继任][party-store]已有。缺现任队长授权的主动转移。 |
| `party_leader` | 从属 | 推送 | [队伍快照][parties]可查队长。随自动继任和主动转移的授权事件验收。 |
| `party_accept` | 部分 | 请求 | [邀请被接受][parties]已存在。缺队长接受成员主动提出的加入申请。 |
| `party_remove` | 缺失 | 请求 | [成员可自退、受邀者可拒绝][parties]。缺队长移除指定成员或拒绝其加入申请。 |
| `party_close` | 缺失 | 请求 | [队伍存储][party-store]在最后一人离开后关闭。缺队长显式结束、批量清席和使旧邀请失效。 |
| `party_join_request_list` | 缺失 | 请求 | [GET /v1/party-invites][parties]列收到的邀请。缺队长查看待批的加入请求列表。 |
| `party_join_request` | 从属 | 响应或推送 | 随 `party_join` 和 `party_join_request_list` 验收待批列表、定向通知和拒绝后的清除。 |
| `party_matchmaker_add` | 部分 | 请求 | [匹配提交][parties]支持队伍 ID，由队长发起并携所有就绪角色。沿用 `matchmaker_add` 差距，另验队伍变更取消策略。 |
| `party_matchmaker_remove` | 部分 | 请求 | [匹配取消][parties]由队长对当前票据发起。按票取消及队员获知变更随通用匹配验收。 |
| `party_matchmaker_ticket` | 从属 | 响应或推送 | [匹配状态读取与 SSE][parties]、[实时提示][live]支持各成员读取当前情况。随队伍提交验收结果交付。 |
| `party_data` | 缺失 | 推送 | [队伍聊天][social]有独立文本与历史。缺队内可带业务类型和载荷的实时数据路由。 |
| `party_data_send` | 缺失 | 请求 | [队伍聊天][social]是文本发送入口。通用队伍数据需验发送者成员资格和退出后的隔离。 |
| `party_presence_event` | 缺失 | 推送 | [队伍查询][parties]返回成员快照，现有 [SSE][live]无队伍成员主题。 |
| `party_update` | 缺失 | 请求 | [队伍 HTTP][parties]支持就绪和角色变更。缺队长调整标签、开放政策、目录更新。 |

[up-api]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/apigrpc/apigrpc.proto#L89
[up-rt]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/vendor/github.com/heroiclabs/nakama-common/rtapi/realtime.proto#L35
[up-pipeline]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/pipeline.go#L84
[up-session]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_session.go#L58
[up-logout]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_session.go#L95
[up-chat]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_channel.go#L63
[up-board]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_leaderboard.go#L581
[up-event]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_tournament.go#L637
[up-label]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/match_registry.go#L346
[accounts]: ../../../server/platform/backend/http.go#L258
[health]: ../../../server/platform/backend/http.go#L140
[http-ext]: ../../../server/platform/backend/http.go#L219
[reset]: ../../../server/platform/backend/password_reset.go#L94
[identity]: ../../../server/platform/backend/platforms.go#L233
[steam]: ../../../server/platform/backend/steam.go#L57
[operators]: ../../../server/platform/backend/http_admin.go#L47
[social]: ../../../server/platform/backend/http_social.go#L11
[social-profile]: ../../../server/platform/backend/social.go#L60
[guilds]: ../../../server/platform/backend/guilds.go#L245
[chat]: ../../../server/platform/backend/chat.go#L95
[board]: ../../../server/platform/backend/http_leaderboards.go#L8
[reward]: ../../../server/platform/backend/economy.go#L87
[event]: ../../../server/platform/backend/tournaments.go#L226
[storage]: ../../../server/platform/backend/storage.go#L135
[rooms]: ../../../server/platform/backend/http.go#L352
[room-search]: ../../../server/platform/backend/room_search.go#L53
[parties]: ../../../server/platform/backend/http_parties.go#L7
[party-store]: ../../../server/platform/backend/parties.go#L208
[matchmaker]: ../../../server/platform/backend/matchmaker.go#L17
[room-step]: ../../../server/platform/netcode/room.go#L354
[live]: ../../../server/platform/backend/live.go#L191
[wire]: ../../../network/astra/v1/network.proto#L7
