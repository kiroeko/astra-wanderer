# Nakama 服务端扩展点与模块服务

对照本地 Nakama `e33f5e72` 和 Astra `7b8f1ea`。本页登记 Nakama 的 `Initializer`（203 个方法）、`NakamaModule`（151 个方法）、`Match`（7 个方法）和 `MatchDispatcher`（4 个方法）。玩家和运营入口另见对应明细。多语言对同一能力的包装共用条目。状态反映源码现状，验收列用于判断该行为何时真正交付。[上游接口定义][runtime] · [玩家与实时协议](NAKAMA_PLAYER.md) · [运营接口](NAKAMA_CONSOLE.md)

## Initializer 扩展点

| 上游方法 | 状态 | Astra 接入点与独立验收 |
| --- | --- | --- |
| `GetConfig` | 部分 | 已从启动配置装配平台参数。一个玩法可读取自己的已验证配置快照即可闭合对应语义。配置更新应校验版本与作用域，读取与日志应限制敏感字段。 |
| `RegisterRpc` | 已有 | [具名 HTTP RPC](../OPERATIONS.md)可在 Go 宿主登记类型、输入边界、身份和执行逻辑，双宿主验证重名、两种实际玩法、超时与返回值。 |
| `RegisterAuthenticateProvider` | 部分 | [PlatformIdentityVerifier][platforms] 可独立装配渠道验证器，双宿主已验证绑定、登录、解绑及会话撤销。自动创号和自定义会话变量仍按渠道跟踪。 |
| `RegisterIAPProvider` | 部分 | [PlatformPurchaseVerifier][platforms] 可独立注册验单及商品目录。双宿主已验证已核验购买归属、跨宿主重发和唯一发货。订阅、渠道状态通知与多笔收据仍需独立验收。 |
| `RegisterBeforeRt`、`RegisterAfterRt` | 已有 | GNS 按已登记动作类型执行限时的前置拒绝和载荷改写，并在权威提交后隔离观察。真实 UDP 验证改写、拒绝、缓存回执和确定性回放。固定步输入、移动及心跳仍属于各自的传输入口。 [上游调用顺序](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/pipeline.go#L160) · [回归](../../../server/game/native/action_hooks_udp_windows_test.go) |
| `RegisterMatchmakerMatched` | 已有 | `OnGroupReady` 在持久批次上读取匹配结果，并选择房间计划。双宿主验证超时重试和已提交计划接手。玩法可选目标房间，平台统一校验并分配席位。[房间计划](../MATCHMAKING.md#选好队伍后的房间计划) |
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
| `RegisterStorageIndex` | 已有 | 同一集合可声明多个标量索引，支持为每个索引回填、组合检索和两级排序。 [组合查询](../../../server/platform/backend/storage_query_postgres_test.go) |
| `RegisterStorageIndexFilter` | 已有 | Go 或启动 JSON 可注册对象值和受信元数据判定。PostgreSQL 跨宿主执行相同声明，写入和权限变更同事务重建索引。外部数据或时间依赖要结合具体产品定义重投影触发条件。[索引协议](../BACKEND.md#按对象条件进入存档索引) · [回归](../../../server/platform/backend/storage_index_filters_postgres_test.go) |
| `RegisterFleetManager`、`RegisterFleetManagerByName` | 按需 | 自建部署采用已登记宿主与租约选址。选择外部容量供应器时再验按名称注册、动态建实例、回调去重和回收。 [选址](../MATCHMAKING.md#集群调度) |
| `RegisterShutdown` | 已有 | 宿主支持受信关闭前后钩子，回归覆盖顺序、超时、异常隔离和清理。[关服钩子](../BACKEND.md#宿主关闭钩子) |
| `RegisterHttp` | 已有 | [API.Protect][http] 已在正常入口用于挂带账号认证的自定义路由。 |
| `RegisterConsoleHttp` | 等价 | 受信 Go 在现有运营目录注册类型化读写操作。写入绑定目标账号、领域权限和幂等键，业务变更与审计共用平台持有的事务。真实双宿主和 Chrome 验证授权、确认、回滚与重试。[具名运营操作](../OPERATIONS.md#运营台) · [固定版本的注册入口](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go.go#L3773) |

### 玩家 API 前置与后置钩子

前置钩子可拒绝请求或改写允许的输入。后置钩子只观察成功结果，回调超时或失败时保留原响应与已提交结果。账号、社交、存档、榜单与其他已启用入口使用同一个 Go 注册器。玩家事件保留已有的独立类型化入口。渠道或产品未启用的操作按采用决定登记。[端点、作用域与回归][rest] · [玩家入口明细](NAKAMA_PLAYER.md)

| 上游方法 | 状态 | 验收面 |
| --- | --- | --- |
| `RegisterBeforeGetAccount`、`RegisterAfterGetAccount` | 已有 | `accounts.get` 使用已认证的账号与会话，回调只读安全的账号资料。[身份回归][rest-identity] |
| `RegisterBeforeUpdateAccount`、`RegisterAfterUpdateAccount` | 已有 | `accounts.update` 允许改写显示名，仍检查当前资料修订。[账号回归][rest-core] |
| `RegisterBeforeDeleteAccount`、`RegisterAfterDeleteAccount` | 已有 | `accounts.delete` 保持删除证明和账号边界，后置观察已受理的删除。[覆盖表][rest] |
| `RegisterBeforeSessionRefresh`、`RegisterAfterSessionRefresh` | 已有 | `sessions.refresh` 仅对已验证的游戏刷新凭据调用，原令牌在签发事务中复核。[认证回归][rest-core] |
| `RegisterBeforeSessionLogout`、`RegisterAfterSessionLogout` | 已有 | `sessions.logout` 作用于当前已认证会话。[覆盖表][rest] |
| `RegisterBeforeAuthenticateApple`、`RegisterAfterAuthenticateApple` | 按需 | `AuthenticateApple` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticateCustom`、`RegisterAfterAuthenticateCustom` | 按需 | `AuthenticateCustom` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticateDevice`、`RegisterAfterAuthenticateDevice` | 已有 | 可配置的 `sessions.guest` 验证游客密钥并在恢复后观察同一账号。逐设备事后绑定走独立采用决定。[身份回归][rest-identity] |
| `RegisterBeforeAuthenticateEmail`、`RegisterAfterAuthenticateEmail` | 已有 | `accounts.create` 与 `sessions.login` 分别承载注册和用户名登录，凭据在原认证流程验证。[认证回归][rest-core] |
| `RegisterBeforeAuthenticateFacebook`、`RegisterAfterAuthenticateFacebook` | 按需 | `AuthenticateFacebook` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticateFacebookInstantGame`、`RegisterAfterAuthenticateFacebookInstantGame` | 按需 | `AuthenticateFacebookInstantGame` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticateGameCenter`、`RegisterAfterAuthenticateGameCenter` | 按需 | `AuthenticateGameCenter` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticateGoogle`、`RegisterAfterAuthenticateGoogle` | 按需 | `AuthenticateGoogle` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeAuthenticate`、`RegisterAfterAuthenticate` | 已有 | 启用的提供方走 `sessions.platform_login`，签发前不向钩子暴露平台票据。[覆盖表][rest] |
| `RegisterBeforeAuthenticateSteam`、`RegisterAfterAuthenticateSteam` | 已有 | 启用 Steam 时，使用 `sessions.platform_login`，仍验证渠道凭据原件。[覆盖表][rest] |
| `RegisterBeforeListChannelMessages`、`RegisterAfterListChannelMessages` | 已有 | `chat.history` 复核频道权限与页游标。[覆盖表][rest] |
| `RegisterBeforeListFriends`、`RegisterAfterListFriends` | 已有 | `social.friends.list` 和关系目录均可登记，分页保持原权限。[覆盖表][rest] |
| `RegisterBeforeListFriendsOfFriends`、`RegisterAfterListFriendsOfFriends` | 已有 | `social.friends.suggestions` 的二度好友建议通过既有可见性筛选。[覆盖表][rest] |
| `RegisterBeforeAddFriends`、`RegisterAfterAddFriends` | 已有 | `social.friends.request` 与 `social.friends.request_batch` 可登记。双方的同意流程仍然生效。[社交回归][rest-core] |
| `RegisterBeforeDeleteFriends`、`RegisterAfterDeleteFriends` | 已有 | 单项与批次均走 `social.friends.remove` 或 `social.friends.remove_batch`。[覆盖表][rest] |
| `RegisterBeforeBlockFriends`、`RegisterAfterBlockFriends` | 已有 | 单项与批次均有 `social.blocks.add` 和 `social.blocks.add_batch`。[覆盖表][rest] |
| `RegisterBeforeImportFacebookFriends`、`RegisterAfterImportFacebookFriends` | 按需 | `ImportFacebookFriends` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeImportSteamFriends`、`RegisterAfterImportSteamFriends` | 按需 | `ImportSteamFriends` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeCreateGroup`、`RegisterAfterCreateGroup` | 已有 | `guilds.create` 校验改写后的名称、可见性及申请策略。[公会回归][rest-domains] |
| `RegisterBeforeUpdateGroup`、`RegisterAfterUpdateGroup` | 已有 | `guilds.update` 维护公会角色权限和资料修订。[公会回归][rest-domains] |
| `RegisterBeforeDeleteGroup`、`RegisterAfterDeleteGroup` | 已有 | `guilds.delete` 仍由公会当前权限决定。[覆盖表][rest] |
| `RegisterBeforeJoinGroup`、`RegisterAfterJoinGroup` | 已有 | 公开加入使用 `guilds.join`，封闭加入使用独立申请及审批钩子。[公会回归][rest-domains] |
| `RegisterBeforeLeaveGroup`、`RegisterAfterLeaveGroup` | 已有 | 通过 `guilds.remove_member` 走原自离与角色权限规则。[覆盖表][rest] |
| `RegisterBeforeAddGroupUsers`、`RegisterAfterAddGroupUsers` | 已有 | 邀请和申请审批的注册点为 `guilds.invite`、`guilds.applications.review` 与 `guilds.applications.review_batch`。公会规则决定加入路径。[公会回归][rest-domains] |
| `RegisterBeforeBanGroupUsers`、`RegisterAfterBanGroupUsers` | 已有 | `guilds.ban` 按公会核对管理员角色与目标，允许修改封禁时长。[覆盖表][rest] |
| `RegisterBeforeKickGroupUsers`、`RegisterAfterKickGroupUsers` | 已有 | `guilds.remove_member` 冻结目标公会和成员，群组权限照常检查。[覆盖表][rest] |
| `RegisterBeforePromoteGroupUsers`、`RegisterAfterPromoteGroupUsers` | 已有 | `guilds.change_member_role` 可登记，并保留公会角色约束。[公会回归][rest-domains] |
| `RegisterBeforeDemoteGroupUsers`、`RegisterAfterDemoteGroupUsers` | 已有 | `guilds.change_member_role` 也承载降级。[公会回归][rest-domains] |
| `RegisterBeforeListGroupUsers`、`RegisterAfterListGroupUsers` | 已有 | `guilds.current` 返回调用者所在公会及其成员。其他公会成员读取按运营权限开放。[覆盖表][rest] |
| `RegisterBeforeListUserGroups`、`RegisterAfterListUserGroups` | 已有 | `guilds.current` 对应项目的单公会成员关系。[覆盖表][rest] |
| `RegisterBeforeListGroups`、`RegisterAfterListGroups` | 已有 | `guilds.directory` 筛选玩家可见公会。[覆盖表][rest] |
| `RegisterBeforeDeleteLeaderboardRecord`、`RegisterAfterDeleteLeaderboardRecord` | 按项目方案 | 由授信服务和运营路由删除指定周期成绩，玩家只读该榜。[榜单协议][board] |
| `RegisterBeforeDeleteTournamentRecord`、`RegisterAfterDeleteTournamentRecord` | 按项目方案 | 赛事成绩由权威玩法写入和运营校正。玩家入口允许报名与读取。[赛事协议](../TOURNAMENTS.md) |
| `RegisterBeforeListLeaderboardRecords`、`RegisterAfterListLeaderboardRecords` | 已有 | `leaderboards.list` 与通用 `scoreboards.list` 读取榜单数据。[排名回归][rest-core] |
| `RegisterBeforeWriteLeaderboardRecord`、`RegisterAfterWriteLeaderboardRecord` | 按项目方案 | 权威玩法和可信 Go 模块用提交接口，玩家会话不能自行上报比分。[榜单协议][board] |
| `RegisterBeforeListLeaderboardRecordsAroundOwner`、`RegisterAfterListLeaderboardRecordsAroundOwner` | 已有 | `leaderboards.around` 与 `scoreboards.around` 保留请求的角色锚点和周期。[排名回归][rest-core] |
| `RegisterBeforeLinkApple`、`RegisterAfterLinkApple` | 按需 | `LinkApple` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLinkCustom`、`RegisterAfterLinkCustom` | 按需 | `LinkCustom` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLink`、`RegisterAfterLink` | 已有 | 已启用的提供方经 `accounts.platform_link` 进入账户绑定流程。[覆盖表][rest] |
| `RegisterBeforeLinkDevice`、`RegisterAfterLinkDevice` | 按项目方案 | 首次游客账号创建与恢复使用 `sessions.guest`，当前账号模型没有多设备凭据绑定入口。 [身份回归][rest-identity] |
| `RegisterBeforeLinkEmail`、`RegisterAfterLinkEmail` | 已有 | `accounts.guest_upgrade` 一次事务设置邮箱与密码，并退役游客密钥。[身份回归][rest-identity] |
| `RegisterBeforeLinkFacebook`、`RegisterAfterLinkFacebook` | 按需 | `LinkFacebook` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLinkFacebookInstantGame`、`RegisterAfterLinkFacebookInstantGame` | 按需 | `LinkFacebookInstantGame` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLinkGameCenter`、`RegisterAfterLinkGameCenter` | 按需 | `LinkGameCenter` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLinkGoogle`、`RegisterAfterLinkGoogle` | 按需 | `LinkGoogle` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeLinkSteam`、`RegisterAfterLinkSteam` | 已有 | 已启用 Steam 时使用共用 `accounts.platform_link`。[覆盖表][rest] |
| `RegisterBeforeListMatches`、`RegisterAfterListMatches` | 已有 | `rooms.list` 钩子保持房间可见范围，允许改写合法筛选。[覆盖表][rest] |
| `RegisterBeforeGetMatchmakerStats`、`RegisterAfterGetMatchmakerStats` | 已有 | `matchmaking.queues` 可登记并保留匿名队列投影。[覆盖表][rest] |
| `RegisterBeforeListNotifications`、`RegisterAfterListNotifications` | 已有 | `notifications.list` 只读取当前账号的收件箱。[覆盖表][rest] |
| `RegisterBeforeDeleteNotifications`、`RegisterAfterDeleteNotifications` | 已有 | `notifications.delete` 可缩减或调整本人收件箱中的待删除项，查询复核收件归属。[覆盖表][rest] |
| `RegisterBeforeListStorageObjects`、`RegisterAfterListStorageObjects` | 已有 | `storage.list` 固定集合与所有者，保留对象 ACL。[存档回归][rest-core] |
| `RegisterBeforeReadStorageObjects`、`RegisterAfterReadStorageObjects` | 已有 | `storage.read` 与 `storage.batch_read` 复核每项 ACL。[存档回归][rest-core] |
| `RegisterBeforeWriteStorageObjects`、`RegisterAfterWriteStorageObjects` | 已有 | `storage.write` 与 `storage.batch_write` 允许改写属性值，保留所有者、键与修订。[存档回归][rest-core] |
| `RegisterBeforeDeleteStorageObjects`、`RegisterAfterDeleteStorageObjects` | 已有 | `storage.delete` 与 `storage.batch_delete` 保留所有者、键与修订。[存档回归][rest-core] |
| `RegisterBeforeJoinTournament`、`RegisterAfterJoinTournament` | 已有 | `tournaments.join` 沿用公开报名周期、角色资格及冷却。[覆盖表][rest] |
| `RegisterBeforeListTournamentRecords`、`RegisterAfterListTournamentRecords` | 已有 | `tournaments.ranks` 读取指定赛事周期。[覆盖表][rest] |
| `RegisterBeforeListTournaments`、`RegisterAfterListTournaments` | 已有 | `tournaments.directory` 支持目录筛选。[覆盖表][rest] |
| `RegisterBeforeWriteTournamentRecord`、`RegisterAfterWriteTournamentRecord` | 按项目方案 | 权威玩法和可信 Go 模块控制成绩，玩家入口沿用报名与读取。[赛事协议](../TOURNAMENTS.md) |
| `RegisterBeforeListTournamentRecordsAroundOwner`、`RegisterAfterListTournamentRecordsAroundOwner` | 已有 | `tournaments.around` 在同一赛期保留角色查询的锚点。[覆盖表][rest] |
| `RegisterBeforeValidatePurchaseApple`、`RegisterAfterValidatePurchaseApple` | 按需 | `ValidatePurchaseApple` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidateSubscriptionApple`、`RegisterAfterValidateSubscriptionApple` | 按需 | `ValidateSubscriptionApple` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidatePurchaseGoogle`、`RegisterAfterValidatePurchaseGoogle` | 按需 | `ValidatePurchaseGoogle` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidateSubscriptionGoogle`、`RegisterAfterValidateSubscriptionGoogle` | 按需 | `ValidateSubscriptionGoogle` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidatePurchaseHuawei`、`RegisterAfterValidatePurchaseHuawei` | 按需 | `ValidatePurchaseHuawei` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidatePurchaseFacebookInstant`、`RegisterAfterValidatePurchaseFacebookInstant` | 按需 | `ValidatePurchaseFacebookInstant` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidatePurchaseSamsung`、`RegisterAfterValidatePurchaseSamsung` | 按需 | `ValidatePurchaseSamsung` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeValidatePurchase`、`RegisterAfterValidatePurchase` | 已有 | 启用的购买凭据在 `purchases.redeem` 中由平台适配器验证，可观察验证后的商品和奖励。[覆盖表][rest] |
| `RegisterBeforeValidateSubscription`、`RegisterAfterValidateSubscription` | 按需 | 采用续订类产品后扩充独立的凭据、权益和退款验证。 [渠道采用决定](NAKAMA_PROVIDERS.md) |
| `RegisterBeforeListSubscriptions`、`RegisterAfterListSubscriptions` | 按需 | 续订类产品的已购权益列表随渠道和产品选择。 [渠道采用决定](NAKAMA_PROVIDERS.md) |
| `RegisterBeforeGetSubscription`、`RegisterAfterGetSubscription` | 按需 | 续订类产品的当前权益随渠道和产品选择。 [渠道采用决定](NAKAMA_PROVIDERS.md) |
| `RegisterBeforeUnlinkApple`、`RegisterAfterUnlinkApple` | 按需 | `UnlinkApple` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlinkCustom`、`RegisterAfterUnlinkCustom` | 按需 | `UnlinkCustom` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlink`、`RegisterAfterUnlink` | 已有 | 启用的提供方经 `accounts.platform_unlink` 复核最后登录手段及凭据。[覆盖表][rest] |
| `RegisterBeforeUnlinkDevice`、`RegisterAfterUnlinkDevice` | 按项目方案 | 游客转正撤下原密钥。当前账号模型使用该事务完成退役。[身份回归][rest-identity] |
| `RegisterBeforeUnlinkEmail`、`RegisterAfterUnlinkEmail` | 按项目方案 | 本地账号使用用户名登录。账号可按已启用的身份提供方规则管理外部绑定。 [覆盖表][rest] |
| `RegisterBeforeUnlinkFacebook`、`RegisterAfterUnlinkFacebook` | 按需 | `UnlinkFacebook` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlinkFacebookInstantGame`、`RegisterAfterUnlinkFacebookInstantGame` | 按需 | `UnlinkFacebookInstantGame` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlinkGameCenter`、`RegisterAfterUnlinkGameCenter` | 按需 | `UnlinkGameCenter` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlinkGoogle`、`RegisterAfterUnlinkGoogle` | 按需 | `UnlinkGoogle` 接入对应渠道后，验证该操作的前后置钩子。 |
| `RegisterBeforeUnlinkSteam`、`RegisterAfterUnlinkSteam` | 已有 | Steam 身份解除走现有 `accounts.platform_unlink`。[覆盖表][rest] |
| `RegisterBeforeGetUsers`、`RegisterAfterGetUsers` | 已有 | `social.accounts.lookup` 服从账号公开范围和屏蔽规则。[社交回归][rest-core] |
| `RegisterBeforeListParties`、`RegisterAfterListParties` | 已有 | `parties.directory` 读取允许玩家发现的队伍。[覆盖表][rest] |

## Match 与 MatchDispatcher

| 接口 | 上游方法 | 状态 | Astra 接入点与独立验收 |
| --- | --- | --- | --- |
| Match | `MatchInit` | 已有 | [WorldFactory / InitialFrame][world] 接收初始配置，生成首帧并检查 tick 率。 |
| Match | `MatchJoinAttempt` | 已有 | 每房插件用最近提交的只读权威状态检查已认证申请，并可返回已登记的拒绝原因。真实 GNS 和 C# 验证一次性票、拒绝接管和保留原席位。[房间插件](../ROOM_PLUGINS.md#生命周期与顺序) · [跨进程回归](../../../server/game/native/room_authority_udp_windows_test.go) |
| Match | `MatchJoin` | 已有 | [TickInput.Seats][world] 把经过确认的入席和初始载荷交给模拟。 |
| Match | `MatchLeave` | 已有 | [TickInput.Seats][world] 将离席交给模拟，房间区分断线恢复与席位最终回收。 |
| Match | `MatchLoop` | 已有 | [World.Step][world] 在权威 tick 消费输入并返回角色、记录和事件。 |
| Match | `MatchTerminate` | 已有 | 计划关闭时每房用权威 tick 接收原因和截止 tick，仍可沿用正常结算、状态发布和回放。双宿主与生产 Windows 进程验收关闭、失去权威、期限和分配回滚。 [计划关闭房间](../BACKEND.md#计划关闭房间) · [上游房间调用](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/match_handler.go) |
| Match | `MatchSignal` | 已有 | 名称明确的受信请求进入权威 tick，支持跨宿主路由、应答、期限、有限队列及权威输入重放。[信号验收](../../../server/platform/backend/room_signal_postgres_test.go) |
| MatchDispatcher | `BroadcastMessage` | 已有 | `Frame.Events` 支持按名单和可见性发送，可逐条选择可靠或可丢弃交付。真实 GNS 验证同 tick 混合投递、原始索引、指定席位与区域筛选。[事件协议](../../network/PROTOCOL.md#可丢弃的房间事件) |
| MatchDispatcher | `BroadcastMessageDeferred` | 已有 | `Frame.Events` 在权威帧提交后投递，保留每条事件的交付选择。可靠事件还可用 `AfterRecords` 等待接收端的完整记录。拥塞联测验证可丢弃事件丢失时，可靠记录、回执和快照继续交付。[状态和效果顺序](../../network/PROTOCOL.md#状态和效果的顺序) |
| MatchDispatcher | `MatchKick` | 已有 | 权威步用 `Frame.KickActors` 提出处置，提交成功后收回席位和恢复凭据。可信服务和运营也可从 [Room.Leave][control] 发起。[跨进程回归](../../../server/game/native/room_authority_udp_windows_test.go) |
| MatchDispatcher | `MatchLabelUpdate` | 已有 | 运行中可以更新房间标签。双宿主回归验证新标签找到原房、旧标签移除、出入容量变化期间的显式设置。 [房间目录回归](../../../server/platform/backend/room_listing_postgres_test.go) |

## NakamaModule 服务调用

| 上游方法 | 状态 | Astra 接入点与独立验收 |
| --- | --- | --- |
| `Authenticate`、`AuthenticateEmail`、`AuthenticateSteam` | 部分 | [账号][auth] 有用户名注册、登录和渠道登录。验收统一提供方调用能拿到账号 ID 与是否新建，同一提供方标识并发首登只建一次。 |
| `AuthenticateApple`、`AuthenticateCustom`、`AuthenticateDevice`、`AuthenticateFacebook`、`AuthenticateFacebookInstantGame`、`AuthenticateGameCenter`、`AuthenticateGoogle` | 按需 | 根据终端和发行渠道决定。已接入的各个渠道分别验初登、账号绑定、撤销和重放。 |
| `AuthenticateTokenGenerate` | 架构选择 | [登录和刷新][auth] 统一签发并撤销与会话表关联的凭据。玩法通过具名操作和准入参数传递调用上下文。独立签发方或逐会话寿命随认证渠道评估。 |
| `AccountGetId`、`AccountsGetId` | 等价 | 受信 Go 和运营按稳定账号 ID 批查，保持首次顺序并跳过缺失或正在删除的账号。凭据和设备标识独立于账号资料，运营身份字段按 ACL 裁切。[批查协议](../ACCOUNTS.md#按-id-批量读取账号) · [上游账号投影](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go_nakama.go#L510) |
| `AccountUpdateId` | 部分 | 注册时可写显示名。[账号入口][http] 需支持经校验的已存在账号资料更新，跨节点即时可读。 |
| `AccountDeleteId`、`AccountExportId`、`AccountImportId` | 已有 | 运营删除、账号数据导出，以及预览后导入各有权限、审计及双宿主回归。 [账号协议](../ACCOUNTS.md) · [导入回归](../../../server/platform/backend/account_import_apply_postgres_test.go) |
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
| `SessionDisconnect`、`SessionLogout` | 等价 | 受信 Go 按账号及登录会话定位当时的连接并定向断开，验证双宿主 SSE、GNS、同账号其他登录和 Redis 回退。[Logout][auth] 处理身份凭据的撤销。Astra 绑定当前请求凭据或明确的运营撤销范围。[实时断开协议](../PLATFORM_EVENTS.md#定向断开一次游戏登录的实时连接) · [上游会话入口](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go_nakama.go#L1634) |
| `MatchCreate`、`MatchGet`、`MatchList` | 已有 | [Rooms][rooms] 可新建，并可按实例 ID 取共享摘要或按玩法、标签、可见性和连接人数分页。真实 PostgreSQL 验证跨宿主、私有房、子房和租约过期。名单由授权的房间详情提供。[受信目录](../ROOM_INSPECTION.md#可信-go-目录查询) |
| `MatchSignal` | 已有 | 与 `Match.MatchSignal` 共用跨宿主应答及其错误、超时、房间关闭和回放验收。[信号回归](../../../server/platform/backend/room_signal_postgres_test.go) |
| `NotificationSend`、`NotificationsSend`、`NotificationSendAll` | 已有 | 受信 Go 支持单条或整批持久通知、定向在线通知和活跃订阅广播。持续全服公告沿用后台分页。真实 PostgreSQL、Redis 和 C# 验证整批回滚、跨宿主重试、接收者隔离、断开重连以及广播受众的时间边界。[批量协议](../BACKEND.md#批量业务通知与在线投递) · [上游实现](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_notification.go#L58) |
| `NotificationsList`、`NotificationsGetId` | 已有 | 玩家按权限分页。受信模块按明确的接收账号与通知 ID 批读，结果限定活跃通知。 [通知维护](../BACKEND.md#受信通知维护) |
| `NotificationsUpdate`、`NotificationsDelete`、`NotificationsDeleteId` | 已有 | 受信模块可原子更正业务通知内容并批量删除通知。原生类型的关联数据继续由其业务路径产生。真实 PostgreSQL 验证跨宿主、失败回滚、接收者隔离与原投递重试。 [通知回归](../../../server/platform/backend/notification_maintenance_postgres_test.go) |
| `WalletUpdate`、`WalletsUpdate` | 已有 | 单个或多个角色的具名币种增量由受信的 `Store.MultiUpdate` 原子提交。真实 PostgreSQL 验证跨币种整批回滚、并发余额争用、幂等回执和强制流水。[钱包协议](../DATA.md#钱包与资产流水) |
| `WalletLedgerUpdate`、`WalletLedgerList` | 等价 | 受信 Go 和运营可分页阅读角色流水，并按原流水追加具名说明。运营还可检索账号全部角色的流水。真实 PostgreSQL 验证并发幂等、页边界、审计原子性及原金额和收据完整。[流水附注](../BACKEND.md#资产流水附注) · [上游流水元数据](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go_nakama.go#L2085) |
| `StorageList`、`StorageRead` | 已有 | 支持集合分页、按对象权限读取、批量及服务端系统所有者访问。[存档协议](../DATA.md) |
| `StorageWrite`、`StorageDelete` | 已有 | 批次原子写删、按修订条件执行和同事务更新索引。跨拥有者导入另见运营入口。[批量回归](../../../server/platform/backend/storage_batch_postgres_test.go) |
| `StorageWriteRetry` | 已有 | 受信 Go 可以重算有版本冲突的读写批次。验证只读依赖、预算和业务拒绝。[重试回归](../../../server/platform/backend/storage_retry_postgres_test.go) |
| `StorageIndexList` | 已有 | 已声明字段支持必选和备选条件、最多两级排序、稳定键集分页和权限限制。真实 PostgreSQL、Chromium 与 C# SDK 验证并列和缺值、精确数字、游标和集合撤权。 [索引][index] · [组合查询回归](../../../server/platform/backend/storage_query_postgres_test.go) · [上游查询与排序](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/storage_index.go#L254) |
| `MultiUpdate` | 已有 | 账号显示名、存档对象写删与索引、具名钱包及流水可一起提交。真实 PostgreSQL 验证最后一项失败回滚及并发重试。受信 Go 调用方负责目标授权。[行为回归](../../../server/platform/backend/multi_update_postgres_test.go) |
| `LeaderboardCreate`、`LeaderboardDelete` | 已有 | 受信 Go 和运营可管理独立分数榜，支持固定或日历周期、评分方向、更新规则和每期次数限制。同名重建使用新的实例 ID。[独立分数榜](../LEADERBOARDS.md) |
| `LeaderboardList`、`LeaderboardsGetId` | 已有 | 分数榜目录支持分页，受信 Go 按明确榜单实例 ID 批查，跳过不可用定义。同键重建与已删除实例的行为使用真实 PostgreSQL 验证。[定义批查回归](../../../server/platform/backend/definition_lookup_postgres_test.go) |
| `LeaderboardRanksDisable` | 架构选择 | Astra 在 PostgreSQL 读取权威成绩的绝对名次，没有须按榜停用的独立排名缓存。 |
| `LeaderboardRecordsList`、`LeaderboardRecordsListCursorFromRank`、`LeaderboardRecordsHaystack` | 已有 | 分数榜支持键集页、按绝对名次取页或生成游标、指定角色附近排名，并列按角色 ID 稳定排序。验证历史窗、删除上个锚点和跨宿主继续。 [榜单协议](../LEADERBOARDS.md#玩家查询) · [专项回归](../../../server/platform/backend/leaderboards_rank_cursor_postgres_test.go) |
| `LeaderboardRecordWrite` | 已有 | 受信 Go 支持主分、副分、升降排序、覆盖、最好、累加和递减。写入绑定周期和请求键，真实 PostgreSQL 验证竞争、超时和重试。[独立分数榜](../LEADERBOARDS.md) |
| `LeaderboardRecordDelete` | 已有 | 受信 Go 和运营可移除指定榜单窗口的成绩，剩余成绩重新排名。[分数榜](../LEADERBOARDS.md) |
| `PurchaseValidate`、`PurchaseValidateApple`、`PurchaseValidateGoogle`、`PurchaseValidateHuawei`、`PurchaseValidateFacebookInstant`、`PurchaseValidateSamsung` | 部分 | [Steam 渠道][platforms] 可验证和幂等交付一次性订单。其他提供方根据发行选择逐个验同一订单重发与异常状态。 |
| `PurchasesList`、`PurchaseGetByTransactionId` | 部分 | 有商店订单唯一键与流水。补业务侧交易查单、运营分页对账、渠道和用户边界。 |
| `SubscriptionValidate`、`SubscriptionValidateApple`、`SubscriptionValidateGoogle`、`SubscriptionsList`、`SubscriptionGetByProductId` | 按需 | 订阅验证、续期/退款、按商品读取权益与历史分页独立验收。 |
| `TournamentCreate`、`TournamentDelete`、`TournamentJoin` | 等价 | [赛事][tournament] 支持单期与周期创建、报名上限和尝试次数。可提前取消未结算实例，阻止剩余工作并保留历史。真实双宿主验证最后一席争抢、取消和结算竞态、审计失败及下一期独立运行。[取消回归](../../../server/platform/backend/tournaments_cancel_postgres_test.go) · [上游删除入口](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go_nakama.go#L3036) |
| `TournamentAddAttempt` | 已有 | 受信 Go 与运营按赛事和角色补发尝试次数，回归覆盖时间边界、幂等和配额。[赛事尝试](../TOURNAMENTS.md) |
| `TournamentsGetId`、`TournamentList` | 已有 | [赛事][tournament] 支持按时间和模式分页查日程。受信 Go 按实例 ID 批查，包含已结束和取消的实例，缺失项省略。[定义批查回归](../../../server/platform/backend/definition_lookup_postgres_test.go) |
| `TournamentRanksDisable` | 架构选择 | 赛事名次读取 PostgreSQL 公开成绩，没有须按期停用的独立排名缓存。 |
| `TournamentRecordsList`、`TournamentRecordsHaystack` | 已有 | 赛事支持从榜首或指定角色附近分页，可批查绝对名次，游标绑定赛期和范围。[赛事分页回归](../../../server/platform/backend/tournaments_around_postgres_test.go) |
| `TournamentRecordWrite`、`TournamentRecordDelete` | 等价 | 受信 Go 提交或移除主分和次分，实例固定规则接入报名、次数、取消和结算。运营可审计地修正公开成绩。真实 PostgreSQL 验证同分、零分和负分、并发幂等、周期及结算后历史。[主分和次分](../TOURNAMENTS.md#主分和次分) · [上游计分入口](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go_nakama.go#L3219) |
| `GroupsGetId`、`GroupCreate`、`GroupUpdate`、`GroupDelete` | 已有 | [公会][guilds] 支持创建、资料和容量维护及解散。受信 Go 可按公会实例 ID 批查公开投影。[定义批查回归](../../../server/platform/backend/definition_lookup_postgres_test.go) |
| `GroupUserJoin`、`GroupUserLeave`、`GroupUsersAdd` | 已有 | [公会][guilds] 支持公开或邀请加入、退出和授权批量接纳。批次校验资格和容量，并原子变更。 |
| `GroupUsersBan`、`GroupUsersKick` | 已有 | 公会有授权批量禁入或踢出。验证旧邀请失效、重新加入、批次原子性和踢出后撤销聊天访问。[批量成员回归](../../../server/platform/backend/guild_members_postgres_test.go) |
| `GroupUsersPromote`、`GroupUsersDemote` | 已有 | 会长以同一权限规则单次或批量变更角色。真实双宿主验证末项失败回滚和会长移交竞态，C# 提供批量入口。[批量操作](../GUILDS.md#名单分页和成批成员操作) |
| `GroupUsersList`、`GroupsList` | 已有 | 公会目录和成员名单均分页。成员名单按角色筛选，游标绑定公会和角色，移出后撤销访问。[公会目录][guilds] |
| `GroupsGetRandom`、`UserGroupsList` | 架构选择 | 玩家按条件发现公会，账号采用单一公会归属，个人公会从对应账号或公会入口读取。[公会规则][guilds] |
| `FriendMetadataUpdate` | 已有 | 已接受的关系允许各方整份更新自己的 JSON 对象。HTTP 与 C# 验证自己一侧可读、分页顺序、管理员的常规关系目录省略私有值，以及解除和屏蔽后对象清空。[好友协议](../SOCIAL.md#私有好友元数据) · [回归](../../../server/platform/backend/friend_metadata_postgres_test.go) |
| `FriendsList`、`FriendsAdd`、`FriendsDelete`、`FriendsBlock` | 部分 | 受信 Go 调用支持按关系状态分页，以及对账号 ID 批量申请、解除与屏蔽，整批执行并去重。自定义关系元数据和用户名批量解析还有差距。[好友 Go 入口](../SOCIAL.md#玩家接口) |
| `FriendsOfFriendsList` | 已有 | `Store.FriendSuggestions` 支持按游标获取去重的二度推荐，排除好友、待审申请、屏蔽和封禁账号。结果只提供候选人的基本公开资料。[好友 Go 入口](../SOCIAL.md#玩家接口) |
| `Event` | 基线部分，已补 | `PublishRuntime` 使用与玩家上报相同的异步队列，带可信来源与独立的取消语义。[自定义平台事件](../PLATFORM_EVENTS.md) |
| `MetricsCounterAdd`、`MetricsGaugeSet`、`MetricsTimerRecord` | 已有 | Go 在启动期注册标签固定的计数器、仪表和耗时直方图。真实农场和探索写入两个独立序列，测试并发抓取及 PostgreSQL 停止时继续导出。[业务指标](../BACKEND.md#业务自定义指标) · [上游实现](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go_nakama.go#L4213) |
| `ChannelIdBuild`、`ChannelMessageSend` | 已有 | 按作用域构建频道，并按连接选择持久或临时发送。跨宿主验证屏蔽、撤权及有序新消息。 [频道协议](../SOCIAL.md#聊天频道成员流) |
| `ChannelMessageUpdate`、`ChannelMessageRemove` | 已有 | 持久消息支持作者编辑、撤回及版主删除，仍获授权的观察者收到历史更新提示。 [社交协议](../SOCIAL.md) |
| `ChannelMessagesList` | 已有 | 持久消息历史使用绑定频道的前后游标，读取旧记录或补读漏掉的持久消息。 [社交协议](../SOCIAL.md) |
| `PartyList` | 已有 | 授权目录支持公开招募、标签和空位筛选、分页及申请加入。 [队伍目录回归](../../../server/platform/backend/party_directory_postgres_test.go) |
| `StatusFollow`、`StatusUnfollow` | 已有 | 双宿主验证关注基线、变化推送、取消、屏蔽及同会话授权。 [在线关注回归](../../../server/platform/backend/presence_postgres_test.go) |
| `GetSatori` | 按需 | Nakama 对接外部 LiveOps。把实际所需的配置、实验、受众与事件能力各自验收。 |
| `GetFleetManager`、`GetFleetManagerByName` | 按需 | 当前节点协调以自建部署和当前租约为准。采用外部容量供应器时独立验证发现、创建、连接和回收。 [部署配置](../CONFIGURATION.md#宿主和传输) |

其他 Go 接口提供日志、成员/消息视图、供应商契约及外部 LiveOps 客户端。Fleet Manager 调用、配置 DTO、JS/Lua 独有绑定和第三方服务内部接口还需要逐个核验。[上游接口定义][runtime]

[runtime]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/vendor/github.com/heroiclabs/nakama-common/runtime/runtime.go
[http]: ../../../server/platform/backend/http.go
[platforms]: ../../../server/platform/backend/platforms.go
[matching]: ../../../server/platform/services/rooms/matchmaking
[rooms]: ../../../server/platform/backend/rooms.go
[world]: ../../../server/platform/core/netcode/world.go
[tournament]: ../../../server/platform/backend/tournaments.go
[leaderboard]: ../../../server/platform/backend/leaderboards.go
[room]: ../../../server/platform/core/netcode/room.go
[outbox]: ../../../server/platform/core/outbox/journal.go
[index]: ../../../server/platform/backend/storage_index.go
[host]: ../../../server/cmd/astra/main.go
[operations]: ../../../server/platform/backend/http_admin.go
[control]: ../../../server/platform/core/netcode/room_control.go
[auth]: ../../../server/platform/backend/auth.go
[social]: ../../../server/platform/backend/social.go
[live]: ../../../server/platform/backend/live.go
[notification]: ../../../server/platform/backend/notifications.go
[economy]: ../../../server/platform/backend/economy.go
[storage]: ../../../server/platform/backend/storage.go
[guilds]: ../../../server/platform/backend/guilds.go
[chat]: ../../../server/platform/backend/chat.go
[party]: ../../../server/platform/backend/parties.go
[board]: ../LEADERBOARDS.md
[rest]: ../OPERATIONS.md#现有-rest-入口
[rest-core]: ../../../server/platform/backend/operations_rest_postgres_test.go
[rest-domains]: ../../../server/platform/backend/operations_rest_domains_postgres_test.go
[rest-identity]: ../../../server/platform/backend/operations_rest_identity_postgres_test.go
