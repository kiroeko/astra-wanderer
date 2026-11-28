# Nakama 服务端扩展点与模块服务

对照本地 Nakama `e33f5e72` 和 Astra `7b8f1ea`。本页登记 Nakama 的 `Initializer`（203 个方法）、`NakamaModule`（151 个方法）、`Match`（7 个方法）和 `MatchDispatcher`（4 个方法）。玩家和运营入口另见对应明细。多语言对同一能力的包装共用条目。状态反映源码现状，验收列用于判断该行为何时真正交付。[上游接口定义][runtime] · [玩家与实时协议](NAKAMA_PLAYER.md) · [运营接口](NAKAMA_CONSOLE.md)

## Initializer 扩展点

| 上游方法 | 状态 | Astra 接入点与独立验收 |
| --- | --- | --- |
| `GetConfig` | 部分 | 已从启动配置装配平台参数。一个玩法可读取自己的已验证配置快照即可闭合对应语义。配置更新应校验版本与作用域，读取与日志应限制敏感字段。 |
| `RegisterRpc` | 已有 | [具名 HTTP RPC](../OPERATIONS.md)可在 Go 宿主登记类型、输入边界、身份和执行逻辑，双宿主验证重名、两种实际玩法、超时与返回值。 |
| `RegisterAuthenticateProvider` | 部分 | [PlatformVerifier][platforms] 可装配渠道验证器。验收两种适配器可独立更换，认证和绑定保留相同的重名、冲突、撤回边界。 |
| `RegisterIAPProvider` | 部分 | 同一平台适配器可验证 Steam 一次性购买。验收身份与商品能力可独立声明，记录来源、重发和发货结果，扩展订阅须另验。 |
| `RegisterBeforeRt`、`RegisterAfterRt` | 已有 | GNS 按已登记动作类型执行限时的前置拒绝和载荷改写，并在权威提交后隔离观察。真实 UDP 验证改写、拒绝、缓存回执和确定性回放。固定步输入、移动及心跳仍属于各自的传输入口。 [上游调用顺序](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/pipeline.go#L160) · [回归](../../../server/game/native/action_hooks_udp_windows_test.go) |
| `RegisterMatchmakerMatched` | 部分 | `OnGroupReady` 在持久批次上读取匹配结果，并选择房间计划。双宿主验证超时重试和已提交计划接手。玩法可选目标房间，平台统一校验并分配席位。[房间计划](../MATCHMAKING.md#选好队伍后的房间计划) |
| `RegisterMatchmakerOverride` | 已有 | 模式用 `Compare` 拒绝候选，也可用 `Group` 提交整轮组合。平台按同一套硬约束核对，并在超时或非法输出后保留原票据。[候选比较](../MATCHMAKING.md#比较候选票据) · [整批选择](../MATCHMAKING.md#一轮选择多组) |
| `RegisterMatchmakerProcessor` | 已有 | `MatchPolicy.Group` 一轮选择多组互不重复的整队票。验收每种玩法最多 4,096 张候选、50 毫秒预算、跨宿主起点和确认、末组失效时回滚全部认领。[真实 PostgreSQL 回归](../../../server/platform/backend/match_group_postgres_test.go) |
| `RegisterMatch` | 已有 | [backend.Mode][rooms] 和 [netcode.World][world] 用 Go 注册编译期玩法。验收至少两模式在宿主内各自使用所属的世界工厂。 |
| `RegisterTournamentEnd` | 等价 | 赛事结束后，可由受信 Go 回调读取结算结果及最终排名。回调使用稳定操作 ID，处理效果与投递确认可在同一事务提交。双宿主验证失败重试和恢复接手。[赛事结算][tournament] |
| `RegisterTournamentReset` | 等价 | Astra 为周期赛事创建各自独立的实例。监听新一期开放边界可初始化该场状态，旧实例继续按各自的赛程结算。停机跨过多次边界后，可补发开放和结束回调。[赛事结算][tournament] |
| `RegisterLeaderboardReset` | 已有 | 独立榜周期切换后提供可重复投递的受信回调。跨宿主验收租约、幂等和恢复。[重置回归](../../../server/platform/backend/leaderboards_resets_postgres_test.go) |
| `RegisterPurchaseNotificationApple`、`RegisterIAPPurchaseNotification`、`RegisterPurchaseNotificationGoogle` | 按需 | 按商店接入。验收购买事件带原始交易引用，重复通知只交付一次权益，后到的旧状态有明确处理。 |
| `RegisterSubscriptionNotificationApple`、`RegisterIAPSubscriptionNotification`、`RegisterSubscriptionNotificationGoogle` | 按需 | 订阅生命周期独立于一次性购买。验收续期、过期、退款/撤销以及重复回调产生一致的最终权益。 |
| `RegisterEvent` | 基线部分，已补 | Go 宿主可注册多个进程内消费者。队列、回调预算、繁忙响应与失败计数经慢回调和异常用例验证。[自定义平台事件](../PLATFORM_EVENTS.md) |
| `RegisterEventSessionStart`、`RegisterEventSessionEnd` | 已有 | 可信 Go 事件处理器观察实际通过认证的 SSE 连接及 GNS 逻辑席位。双宿主验证合并订阅、恢复和撤权，真实 GNS 验证原席接管、主动离开、到期和权威失效。账号登录和刷新另由会话操作钩子观察。 [实时生命周期](../PLATFORM_EVENTS.md#认证实时会话的生命周期) · [上游接入边界](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/session_ws.go#L188) |
| `RegisterStorageIndex` | 部分 | [存储索引][index] 可声明单字段索引。验收多索引注册、查询稳定排序、写入与回填一致性。 |
| `RegisterStorageIndexFilter` | 已有 | Go 或启动 JSON 可注册按对象值判断索引资格的声明式规则。PostgreSQL 跨宿主执行相同规则，并验证回填、进入退出和事务回滚。依赖外部数据或时间的动态回调需要另外定义重投影触发条件。[索引协议](../BACKEND.md#按对象条件进入存档索引) · [回归](../../../server/platform/backend/storage_index_filters_postgres_test.go) |
| `RegisterFleetManager`、`RegisterFleetManagerByName` | 缺失 | 节点目录选择已有宿主。验收注册两个供应器，按名称选取，创建回调去重，失败能撤销临时预留。 |
| `RegisterShutdown` | 已有 | 宿主支持受信关闭前后钩子，回归覆盖顺序、超时、异常隔离和清理。[关服钩子](../BACKEND.md#宿主关闭钩子) |
| `RegisterHttp` | 已有 | [API.Protect][http] 已在正常入口用于挂带账号认证的自定义路由。 |
| `RegisterConsoleHttp` | 部分 | [运营路由][operations] 已共享身份与角色处理。验收游戏可登记一条扩展运营路由并沿用权限、错误映射与审计。 |

### 玩家 API 前置与后置钩子

以下入口共同需要可登记的钩子。对每个操作分别验证前置钩子是否可以拒绝或校验修改后的参数，后置钩子获得何种结果，失败和超时是否隔离。以实际启用的功能验收，身份和商店渠道的范围以[玩家入口明细](NAKAMA_PLAYER.md)为准。Astra 的 [Protect 与平台端点][http] 已有认证和错误映射，缺按操作注册通用前后钩子的入口。

| 上游方法 | 状态 | 验收面 |
| --- | --- | --- |
| `RegisterBeforeGetAccount`、`RegisterAfterGetAccount` | 缺失 | `GetAccount` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeUpdateAccount`、`RegisterAfterUpdateAccount` | 缺失 | `UpdateAccount` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeDeleteAccount`、`RegisterAfterDeleteAccount` | 缺失 | `DeleteAccount` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeSessionRefresh`、`RegisterAfterSessionRefresh` | 缺失 | `SessionRefresh` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeSessionLogout`、`RegisterAfterSessionLogout` | 缺失 | `SessionLogout` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeAuthenticateApple`、`RegisterAfterAuthenticateApple` | 按需 | `AuthenticateApple` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticateCustom`、`RegisterAfterAuthenticateCustom` | 按需 | `AuthenticateCustom` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticateDevice`、`RegisterAfterAuthenticateDevice` | 按需 | `AuthenticateDevice` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticateEmail`、`RegisterAfterAuthenticateEmail` | 缺失 | `AuthenticateEmail` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeAuthenticateFacebook`、`RegisterAfterAuthenticateFacebook` | 按需 | `AuthenticateFacebook` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticateFacebookInstantGame`、`RegisterAfterAuthenticateFacebookInstantGame` | 按需 | `AuthenticateFacebookInstantGame` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticateGameCenter`、`RegisterAfterAuthenticateGameCenter` | 按需 | `AuthenticateGameCenter` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticateGoogle`、`RegisterAfterAuthenticateGoogle` | 按需 | `AuthenticateGoogle` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticate`、`RegisterAfterAuthenticate` | 缺失 | `Authenticate` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeAuthenticateSteam`、`RegisterAfterAuthenticateSteam` | 缺失 | `AuthenticateSteam` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListChannelMessages`、`RegisterAfterListChannelMessages` | 缺失 | `ListChannelMessages` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListFriends`、`RegisterAfterListFriends` | 缺失 | `ListFriends` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListFriendsOfFriends`、`RegisterAfterListFriendsOfFriends` | 缺失 | `ListFriendsOfFriends` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeAddFriends`、`RegisterAfterAddFriends` | 缺失 | `AddFriends` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeDeleteFriends`、`RegisterAfterDeleteFriends` | 缺失 | `DeleteFriends` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeBlockFriends`、`RegisterAfterBlockFriends` | 缺失 | `BlockFriends` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeImportFacebookFriends`、`RegisterAfterImportFacebookFriends` | 按需 | `ImportFacebookFriends` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeImportSteamFriends`、`RegisterAfterImportSteamFriends` | 按需 | `ImportSteamFriends` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeCreateGroup`、`RegisterAfterCreateGroup` | 缺失 | `CreateGroup` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeUpdateGroup`、`RegisterAfterUpdateGroup` | 缺失 | `UpdateGroup` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeDeleteGroup`、`RegisterAfterDeleteGroup` | 缺失 | `DeleteGroup` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeJoinGroup`、`RegisterAfterJoinGroup` | 缺失 | `JoinGroup` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeLeaveGroup`、`RegisterAfterLeaveGroup` | 缺失 | `LeaveGroup` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeAddGroupUsers`、`RegisterAfterAddGroupUsers` | 缺失 | `AddGroupUsers` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeBanGroupUsers`、`RegisterAfterBanGroupUsers` | 缺失 | `BanGroupUsers` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeKickGroupUsers`、`RegisterAfterKickGroupUsers` | 缺失 | `KickGroupUsers` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforePromoteGroupUsers`、`RegisterAfterPromoteGroupUsers` | 缺失 | `PromoteGroupUsers` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeDemoteGroupUsers`、`RegisterAfterDemoteGroupUsers` | 缺失 | `DemoteGroupUsers` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListGroupUsers`、`RegisterAfterListGroupUsers` | 缺失 | `ListGroupUsers` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListUserGroups`、`RegisterAfterListUserGroups` | 缺失 | `ListUserGroups` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListGroups`、`RegisterAfterListGroups` | 缺失 | `ListGroups` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeDeleteLeaderboardRecord`、`RegisterAfterDeleteLeaderboardRecord` | 缺失 | `DeleteLeaderboardRecord` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeDeleteTournamentRecord`、`RegisterAfterDeleteTournamentRecord` | 缺失 | `DeleteTournamentRecord` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListLeaderboardRecords`、`RegisterAfterListLeaderboardRecords` | 缺失 | `ListLeaderboardRecords` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeWriteLeaderboardRecord`、`RegisterAfterWriteLeaderboardRecord` | 缺失 | `WriteLeaderboardRecord` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListLeaderboardRecordsAroundOwner`、`RegisterAfterListLeaderboardRecordsAroundOwner` | 缺失 | `ListLeaderboardRecordsAroundOwner` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeLinkApple`、`RegisterAfterLinkApple` | 按需 | `LinkApple` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLinkCustom`、`RegisterAfterLinkCustom` | 按需 | `LinkCustom` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLink`、`RegisterAfterLink` | 缺失 | `Link` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeLinkDevice`、`RegisterAfterLinkDevice` | 按需 | `LinkDevice` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLinkEmail`、`RegisterAfterLinkEmail` | 缺失 | `LinkEmail` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeLinkFacebook`、`RegisterAfterLinkFacebook` | 按需 | `LinkFacebook` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLinkFacebookInstantGame`、`RegisterAfterLinkFacebookInstantGame` | 按需 | `LinkFacebookInstantGame` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLinkGameCenter`、`RegisterAfterLinkGameCenter` | 按需 | `LinkGameCenter` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLinkGoogle`、`RegisterAfterLinkGoogle` | 按需 | `LinkGoogle` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLinkSteam`、`RegisterAfterLinkSteam` | 缺失 | `LinkSteam` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListMatches`、`RegisterAfterListMatches` | 缺失 | `ListMatches` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeGetMatchmakerStats`、`RegisterAfterGetMatchmakerStats` | 缺失 | `GetMatchmakerStats` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListNotifications`、`RegisterAfterListNotifications` | 缺失 | `ListNotifications` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeDeleteNotifications`、`RegisterAfterDeleteNotifications` | 缺失 | `DeleteNotifications` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListStorageObjects`、`RegisterAfterListStorageObjects` | 缺失 | `ListStorageObjects` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeReadStorageObjects`、`RegisterAfterReadStorageObjects` | 缺失 | `ReadStorageObjects` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeWriteStorageObjects`、`RegisterAfterWriteStorageObjects` | 缺失 | `WriteStorageObjects` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeDeleteStorageObjects`、`RegisterAfterDeleteStorageObjects` | 缺失 | `DeleteStorageObjects` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeJoinTournament`、`RegisterAfterJoinTournament` | 缺失 | `JoinTournament` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListTournamentRecords`、`RegisterAfterListTournamentRecords` | 缺失 | `ListTournamentRecords` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListTournaments`、`RegisterAfterListTournaments` | 缺失 | `ListTournaments` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeWriteTournamentRecord`、`RegisterAfterWriteTournamentRecord` | 缺失 | `WriteTournamentRecord` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListTournamentRecordsAroundOwner`、`RegisterAfterListTournamentRecordsAroundOwner` | 缺失 | 角色附近的赛事入口已通过双宿主验收。按操作注册前置与后置钩子仍待实现。[赛事协议](../TOURNAMENTS.md#http-和客户端) |
| `RegisterBeforeValidatePurchaseApple`、`RegisterAfterValidatePurchaseApple` | 按需 | `ValidatePurchaseApple` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidateSubscriptionApple`、`RegisterAfterValidateSubscriptionApple` | 按需 | `ValidateSubscriptionApple` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidatePurchaseGoogle`、`RegisterAfterValidatePurchaseGoogle` | 按需 | `ValidatePurchaseGoogle` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidateSubscriptionGoogle`、`RegisterAfterValidateSubscriptionGoogle` | 按需 | `ValidateSubscriptionGoogle` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidatePurchaseHuawei`、`RegisterAfterValidatePurchaseHuawei` | 按需 | `ValidatePurchaseHuawei` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidatePurchaseFacebookInstant`、`RegisterAfterValidatePurchaseFacebookInstant` | 按需 | `ValidatePurchaseFacebookInstant` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidatePurchaseSamsung`、`RegisterAfterValidatePurchaseSamsung` | 按需 | `ValidatePurchaseSamsung` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidatePurchase`、`RegisterAfterValidatePurchase` | 缺失 | `ValidatePurchase` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeValidateSubscription`、`RegisterAfterValidateSubscription` | 缺失 | `ValidateSubscription` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListSubscriptions`、`RegisterAfterListSubscriptions` | 缺失 | `ListSubscriptions` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeGetSubscription`、`RegisterAfterGetSubscription` | 缺失 | `GetSubscription` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeUnlinkApple`、`RegisterAfterUnlinkApple` | 按需 | `UnlinkApple` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlinkCustom`、`RegisterAfterUnlinkCustom` | 按需 | `UnlinkCustom` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlink`、`RegisterAfterUnlink` | 缺失 | `Unlink` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeUnlinkDevice`、`RegisterAfterUnlinkDevice` | 按需 | `UnlinkDevice` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlinkEmail`、`RegisterAfterUnlinkEmail` | 缺失 | `UnlinkEmail` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeUnlinkFacebook`、`RegisterAfterUnlinkFacebook` | 按需 | `UnlinkFacebook` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlinkFacebookInstantGame`、`RegisterAfterUnlinkFacebookInstantGame` | 按需 | `UnlinkFacebookInstantGame` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlinkGameCenter`、`RegisterAfterUnlinkGameCenter` | 按需 | `UnlinkGameCenter` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlinkGoogle`、`RegisterAfterUnlinkGoogle` | 按需 | `UnlinkGoogle` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlinkSteam`、`RegisterAfterUnlinkSteam` | 缺失 | `UnlinkSteam` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeGetUsers`、`RegisterAfterGetUsers` | 缺失 | `GetUsers` 需要同一操作的前置与后置行为验收。 |
| `RegisterBeforeListParties`、`RegisterAfterListParties` | 缺失 | `ListParties` 需要同一操作的前置与后置行为验收。 |

## Match 与 MatchDispatcher

| 接口 | 上游方法 | 状态 | Astra 接入点与独立验收 |
| --- | --- | --- | --- |
| Match | `MatchInit` | 已有 | [WorldFactory / InitialFrame][world] 接收初始配置，生成首帧并检查 tick 率。 |
| Match | `MatchJoinAttempt` | 部分 | [房间预留][rooms] 检查容量、身份与房间级开关。验收玩法能按自定义状态单独拒绝一个有效申请，并解释原因。 |
| Match | `MatchJoin` | 已有 | [TickInput.Seats][world] 把经过确认的入席和初始载荷交给模拟。 |
| Match | `MatchLeave` | 已有 | [TickInput.Seats][world] 将离席交给模拟，房间区分断线恢复与席位最终回收。 |
| Match | `MatchLoop` | 已有 | [World.Step][world] 在权威 tick 消费输入并返回角色、记录和事件。 |
| Match | `MatchTerminate` | 部分 | [关服排空][host] 结束世界。验收每房提前知道终止期限，并在限时内做有界收尾。 |
| Match | `MatchSignal` | 已有 | 名称明确的受信请求进入权威 tick，支持跨宿主路由、应答、期限、有限队列及权威输入重放。[信号验收](../../../server/platform/backend/room_signal_postgres_test.go) |
| MatchDispatcher | `BroadcastMessage` | 已有 | `Frame.Events` 支持按名单和可见性发送，可逐条选择可靠或可丢弃交付。真实 GNS 验证同 tick 混合投递、原始索引、指定席位与区域筛选。[事件协议](../../network/PROTOCOL.md#可丢弃的房间事件) |
| MatchDispatcher | `BroadcastMessageDeferred` | 已有 | `Frame.Events` 在权威帧提交后投递，保留每条事件的交付选择。可靠事件还可用 `AfterRecords` 等待接收端的完整记录。拥塞联测验证可丢弃事件丢失时，可靠记录、回执和快照继续交付。[状态和效果顺序](../../network/PROTOCOL.md#状态和效果的顺序) |
| MatchDispatcher | `MatchKick` | 部分 | 有 [operator 路由][operations] 与 [Room.Leave][control]。验收玩法可踢出指定在场席位、处理并发重连，原恢复凭证正确失效。 |
| MatchDispatcher | `MatchLabelUpdate` | 缺失 | [Rooms.Create][rooms] 固化初始目录字段。验收运行中改标签后，另一宿主用新标签找到同一个房间，并从旧标签的结果中移除。 |

## NakamaModule 服务调用

| 上游方法 | 状态 | Astra 接入点与独立验收 |
| --- | --- | --- |
| `Authenticate`、`AuthenticateEmail`、`AuthenticateSteam` | 部分 | [账号][auth] 有邮箱注册、登录和渠道登录。验收统一提供方调用能拿到账号 ID 与是否新建，同一提供方标识并发首登只建一次。 |
| `AuthenticateApple`、`AuthenticateCustom`、`AuthenticateDevice`、`AuthenticateFacebook`、`AuthenticateFacebookInstantGame`、`AuthenticateGameCenter`、`AuthenticateGoogle` | 按需 | 根据终端和发行渠道决定。已接入的各个渠道分别验初登、账号绑定、撤销和重放。 |
| `AuthenticateTokenGenerate` | 部分 | [登录和刷新][auth] 签发受平台会话表约束的凭据。验收受信游戏代码能选择受限的附加会话变量和过期时间，刷新保留或显式替换这些变量。 |
| `AccountGetId`、`AccountsGetId` | 部分 | [运营路由][operations] 可查单账号和列表。需要按明确 ID 读取受信的单条或多条资料、限制调用权限，定义输入重复与缺失账号。 |
| `AccountUpdateId` | 部分 | 注册时可写显示名。[账号入口][http] 需支持经校验的已存在账号资料更新，跨节点即时可读。 |
| `AccountDeleteId`、`AccountExportId`、`AccountImportId` | 缺失 | 三项独立验收。删除处理关联世界与审计，导出覆盖该用户持久数据并受权限限制，导入能预检冲突和重试。 |
| `UsersGetId`、`UsersGetUsername`、`UsersGetFriendStatus` | 部分 | [社交][social] 支持账号名称搜索及好友在线信息。补按 ID 或名称批量取指定用户、每个关系的屏蔽/在线可见性和空结果处理。 |
| `UsersGetRandom` | 缺失 | 验收受控随机抽样可限数量和候选范围，不返回禁止公开的资料。 |
| `UsersBanId`、`UsersUnbanId` | 已有 | [运营路由][operations] 复用平台封禁和解封，覆盖账号新会话与在席连接。 |
| `Link`、`LinkSteam`、`Unlink`、`UnlinkSteam` | 部分 | [渠道身份][platforms] 有关联与解绑。验收通用、受限身份调用保留唯一绑定、最后登录凭据和同时解绑的约束。 |
| `LinkApple`、`LinkCustom`、`LinkDevice`、`LinkEmail`、`LinkFacebook`、`LinkFacebookInstantGame`、`LinkGameCenter`、`LinkGoogle`、`UnlinkApple`、`UnlinkCustom`、`UnlinkDevice`、`UnlinkEmail`、`UnlinkFacebook`、`UnlinkFacebookInstantGame`、`UnlinkGameCenter`、`UnlinkGoogle` | 按需 | 与渠道登录共用身份约束，绑定、解绑分别验收。解绑邮件时应先确定账户能否通过其他已验证凭据进入。 |
| `CronPrev`、`CronNext` | 按需 | 通用计划时间计算可复用 Go 库。验收同一时区下的前后周期边界及跨过夏令时的定义。 |
| `ReadFile` | 按需 | 目前玩法内容由启动配置、嵌入资源或路径加载。只有独立运行时扩展需要访问限定的模块资源时才增加公共入口。 |
| `StreamUserList`、`StreamUserGet`、`StreamCount` | 已有 | [通用实时流](../REALTIME_STREAMS.md)可读取已授权流成员、查单席和计数，支持按策略包含隐藏成员。 |
| `StreamUserJoin`、`StreamUserUpdate`、`StreamUserLeave` | 等价 | 受权游戏会话可通过 HTTP 加入、修改自身状态及离开。双宿主验证去重、同会话接管、过期与旧连接撤销。[实时流](../REALTIME_STREAMS.md) |
| `StreamUserKick`、`StreamClose` | 已有 | 受信 Go 可以指定当前成员或关闭整条流，其余成员继续收取，重开的流具有新代次。[实时流](../REALTIME_STREAMS.md) |
| `StreamSend`、`StreamSendRaw` | 等价 | 按收件席位发送文本或二进制，双宿主验证跨宿主投递、可靠补读、最新值、容量及 Redis 回退。[实时流](../REALTIME_STREAMS.md) |
| `SessionDisconnect`、`SessionLogout` | 部分 | [Logout][auth] 撤销会话，有房间踢人。补按授权会话关闭实时连接并携带原因，明确单会话与账号全部会话的区别。 |
| `MatchCreate`、`MatchGet`、`MatchList` | 部分 | [Rooms][rooms] 可新建、取房摘要与列房。补运行时调用的名单/可见性语义和匹配标签查询。 |
| `MatchSignal` | 已有 | 与 `Match.MatchSignal` 共用跨宿主应答及其错误、超时、房间关闭和回放验收。[信号回归](../../../server/platform/backend/room_signal_postgres_test.go) |
| `NotificationSend`、`NotificationsSend`、`NotificationSendAll` | 已有 | 受信 Go 支持单条或整批持久通知、定向在线通知和活跃订阅广播。持续全服公告沿用后台分页。真实 PostgreSQL、Redis 和 C# 验证整批回滚、跨宿主重试、接收者隔离、断开重连以及广播受众的时间边界。[批量协议](../BACKEND.md#批量业务通知与在线投递) · [上游实现](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_notification.go#L58) |
| `NotificationsList`、`NotificationsGetId` | 部分 | 有本人分页读取和已读状态。补运营或受信代码按明确 ID 批查，验证接收者隔离。 |
| `NotificationsUpdate`、`NotificationsDelete`、`NotificationsDeleteId` | 部分 | [收件箱][notification] 有已读。补内容变更和删除，区分接收者请求与运营请求，一次传多个 ID 的失败语义单验。 |
| `WalletUpdate`、`WalletsUpdate` | 已有 | 单个或多个角色的具名币种增量由受信的 `Store.MultiUpdate` 原子提交。真实 PostgreSQL 验证跨币种整批回滚、并发余额争用、幂等回执和强制流水。[钱包协议](../DATA.md#钱包与资产流水) |
| `WalletLedgerUpdate`、`WalletLedgerList` | 部分 | 有可追溯资产流水及运营分页。验收原交易金额保持稳定、可受控补充说明、多游标页稳定。 |
| `StorageList`、`StorageRead` | 已有 | 支持集合分页、按对象权限读取、批量及服务端系统所有者访问。[存档协议](../DATA.md) |
| `StorageWrite`、`StorageDelete` | 已有 | 批次原子写删、按修订条件执行和同事务更新索引。跨拥有者导入另见运营入口。[批量回归](../../../server/platform/backend/storage_batch_postgres_test.go) |
| `StorageWriteRetry` | 已有 | 受信 Go 可以重算有版本冲突的读写批次。验证只读依赖、预算和业务拒绝。[重试回归](../../../server/platform/backend/storage_retry_postgres_test.go) |
| `StorageIndexList` | 已有 | 已声明字段支持必选和备选条件、最多两级排序、稳定键集分页和权限限制。真实 PostgreSQL、Chromium 与 C# SDK 验证并列和缺值、精确数字、游标和集合撤权。 [索引][index] · [组合查询回归](../../../server/platform/backend/storage_query_postgres_test.go) · [上游查询与排序](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/storage_index.go#L254) |
| `MultiUpdate` | 已有 | 账号显示名、存档对象写删与索引、具名钱包及流水可一起提交。真实 PostgreSQL 验证最后一项失败回滚及并发重试。受信 Go 调用方负责目标授权。[行为回归](../../../server/platform/backend/multi_update_postgres_test.go) |
| `LeaderboardCreate`、`LeaderboardDelete` | 部分 | [胜场榜][leaderboard] 有赛季配置。补独立建榜与删榜、周期和评分方向声明，历史留存与删除权限各自验收。 |
| `LeaderboardList`、`LeaderboardsGetId` | 部分 | 有当前项目的模式/赛季入口。补目录分页与按指定榜单 ID 批查。 |
| `LeaderboardRanksDisable` | 架构选择 | Astra 在 PostgreSQL 读取权威成绩的绝对名次，没有须按榜停用的独立排名缓存。 |
| `LeaderboardRecordsList`、`LeaderboardRecordsListCursorFromRank`、`LeaderboardRecordsHaystack` | 部分 | 有胜场排序分页。分别补指定名次起点的游标、本人附近排名、同分稳定排序。 |
| `LeaderboardRecordWrite` | 部分 | [平台结算][economy] 按玩法选择记录胜场。补独立评分入口、同分附加分数、每榜指定覆盖/最大/最小/累加。 |
| `LeaderboardRecordDelete` | 已有 | 受信 Go 和运营可移除指定榜单窗口的成绩，剩余成绩重新排名。[分数榜](../LEADERBOARDS.md) |
| `PurchaseValidate`、`PurchaseValidateApple`、`PurchaseValidateGoogle`、`PurchaseValidateHuawei`、`PurchaseValidateFacebookInstant`、`PurchaseValidateSamsung` | 部分 | [Steam 渠道][platforms] 可验证和幂等交付一次性订单。其他提供方根据发行选择逐个验同一订单重发与异常状态。 |
| `PurchasesList`、`PurchaseGetByTransactionId` | 部分 | 有商店订单唯一键与流水。补业务侧交易查单、运营分页对账、渠道和用户边界。 |
| `SubscriptionValidate`、`SubscriptionValidateApple`、`SubscriptionValidateGoogle`、`SubscriptionsList`、`SubscriptionGetByProductId` | 按需 | 订阅验证、续期/退款、按商品读取权益与历史分页独立验收。 |
| `TournamentCreate`、`TournamentDelete`、`TournamentJoin` | 部分 | [赛事][tournament] 有固定时间窗口创建与报名。补取消/删除及报名上限，取消时验证已发奖励与保留记录。 |
| `TournamentAddAttempt` | 已有 | 受信 Go 与运营按赛事和角色补发尝试次数，回归覆盖时间边界、幂等和配额。[赛事尝试](../TOURNAMENTS.md) |
| `TournamentsGetId`、`TournamentList` | 部分 | 可读当前赛程列表。补按明确 ID 查多个事件并定义已结束和不可见事件的边界。 |
| `TournamentRanksDisable` | 架构选择 | 赛事名次读取 PostgreSQL 公开成绩，没有须按期停用的独立排名缓存。 |
| `TournamentRecordsList`、`TournamentRecordsHaystack` | 部分 | 有胜场计分和冠军结算。验收完整成绩分页与指定玩家附近位次。 |
| `TournamentRecordWrite`、`TournamentRecordDelete` | 部分 | 权威奖励可计胜场。补通用成绩录入及按权限单条删除，检查截止/关账与积分修订的顺序。 |
| `GroupsGetId`、`GroupCreate`、`GroupUpdate`、`GroupDelete` | 部分 | [公会][guilds] 有创建、查询与解散。补资料/容量维护及批量按 ID 查询，权限和审计分开验收。 |
| `GroupUserJoin`、`GroupUserLeave`、`GroupUsersAdd` | 部分 | 公会具备公开/邀请加入、退出。补批量添加持有不同资格的成员时的原子性与授权。 |
| `GroupUsersBan`、`GroupUsersKick` | 部分 | 可移除成员。禁入和踢出各自验收，旧邀请和并发重新加入应遵循当前状态。 |
| `GroupUsersPromote`、`GroupUsersDemote` | 已有 | [公会角色][guilds] 管理干部升降级。 |
| `GroupUsersList`、`GroupsList`、`GroupsGetRandom`、`UserGroupsList` | 部分 | 有公会目录及成员列表。补按角色筛名单、按用户跨组检索、受控随机样本，验证分页和可见性。 |
| `FriendMetadataUpdate` | 已有 | 已接受的关系允许各方整份更新自己的 JSON 对象。HTTP 与 C# 验证自己一侧可读、分页顺序、管理员的常规关系目录省略私有值，以及解除和屏蔽后对象清空。[好友协议](../SOCIAL.md#私有好友元数据) · [回归](../../../server/platform/backend/friend_metadata_postgres_test.go) |
| `FriendsList`、`FriendsAdd`、`FriendsDelete`、`FriendsBlock` | 部分 | 受信 Go 调用支持按关系状态分页，以及对账号 ID 批量申请、解除与屏蔽，整批执行并去重。自定义关系元数据和用户名批量解析还有差距。[好友 Go 入口](../SOCIAL.md#玩家接口) |
| `FriendsOfFriendsList` | 已有 | `Store.FriendSuggestions` 支持按游标获取去重的二度推荐，排除好友、待审申请、屏蔽和封禁账号。结果只提供候选人的基本公开资料。[好友 Go 入口](../SOCIAL.md#玩家接口) |
| `Event` | 基线部分，已补 | `PublishRuntime` 使用与玩家上报相同的异步队列，带可信来源与独立的取消语义。[自定义平台事件](../PLATFORM_EVENTS.md) |
| `MetricsCounterAdd`、`MetricsGaugeSet`、`MetricsTimerRecord` | 已有 | Go 在启动期注册标签固定的计数器、仪表和耗时直方图。真实农场和探索写入两个独立序列，测试并发抓取及 PostgreSQL 停止时继续导出。[业务指标](../BACKEND.md#业务自定义指标) · [上游实现](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go_nakama.go#L4213) |
| `ChannelIdBuild`、`ChannelMessageSend` | 已有 | [聊天][chat] 按作用域构建频道并校验成员后持久发送。 |
| `ChannelMessageUpdate`、`ChannelMessageRemove` | 部分 | 聊天有版主删除。补作者编辑与撤回，向仍有权限的观察者发送变更。 |
| `ChannelMessagesList` | 部分 | 可读最近记录和 `after` 之后的新消息。补向旧历史翻页、稳定游标、断线后取新消息。游标限定同一频道。 |
| `PartyList` | 部分 | [队伍][party] 可获取成员所在队伍。补公开/隐藏的目录、分页与搜队权限。 |
| `StatusFollow`、`StatusUnfollow` | 缺失 | 验收关注基线、订阅更新、解绑与屏蔽时即时终止。 |
| `GetSatori` | 按需 | Nakama 对接外部 LiveOps。把实际所需的配置、实验、受众与事件能力各自验收。 |
| `GetFleetManager`、`GetFleetManagerByName` | 缺失 | Astra 可选已有节点。按名称发现供应器及节点创建、连接和回收的行为需另核。 |

其他 Go 接口提供日志、成员/消息视图、供应商契约及外部 LiveOps 客户端。Fleet Manager 调用、配置 DTO、JS/Lua 独有绑定和第三方服务内部接口还需要逐个核验。[上游接口定义][runtime]

[runtime]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/vendor/github.com/heroiclabs/nakama-common/runtime/runtime.go
[http]: ../../../server/platform/backend/http.go
[platforms]: ../../../server/platform/backend/platforms.go
[matching]: ../../../server/platform/backend/match_store.go
[rooms]: ../../../server/platform/backend/rooms.go
[world]: ../../../server/platform/netcode/world.go
[tournament]: ../../../server/platform/backend/tournaments.go
[leaderboard]: ../../../server/platform/backend/leaderboards.go
[room]: ../../../server/platform/netcode/room.go
[outbox]: ../../../server/platform/outbox/journal.go
[index]: ../../../server/platform/backend/storage_index.go
[host]: ../../../server/cmd/astra/main_windows.go
[operations]: ../../../server/platform/backend/http_admin.go
[control]: ../../../server/platform/netcode/room_control.go
[auth]: ../../../server/platform/backend/auth.go
[social]: ../../../server/platform/backend/social.go
[live]: ../../../server/platform/backend/live.go
[notification]: ../../../server/platform/backend/notifications.go
[economy]: ../../../server/platform/backend/economy.go
[storage]: ../../../server/platform/backend/storage.go
[guilds]: ../../../server/platform/backend/guilds.go
[chat]: ../../../server/platform/backend/chat.go
[party]: ../../../server/platform/backend/parties.go
