# Nakama 运营接口明细

上游固定为 Nakama `e33f5e72`，Astra 核对基线为 `7b8f1ea`。下表逐个登记 protobuf 的 `service Console` 中 94 个 RPC。按业务编排，方法名保留以便反查源码。运营权限是验收的一部分，玩家接口只能作为已有底层能力的证据。[上游 Console 协议][console] · [Astra 运营路由][admin] · [盘点总表](../CAPABILITIES.md)

**已有**表示在 Astra 的运营入口能完成这一行为，**部分**表示已找到可复用底层或较窄的运营行为，**缺失**表示没有对应操作，**按需**表示依赖特定渠道、外部产品或部署政策，**从属**表示同一操作的包装。条目状态据源码判断，验收列描述可验证的行为。

## 运营身份、会话和权限

| Console RPC | 状态 | Astra 现状及验收 |
| --- | --- | --- |
| `Authenticate` | 已有 | 以用户名或已设置的邮箱、密码和已配置的验证器签发独立运营会话，按地址与账号分别限流。完成强制绑定后才能登录，账号锁定跨宿主生效。[运营认证](../BACKEND.md#运营密码锁定与重置) · [上游认证][auth] |
| `AuthenticateLogout` | 已有 | `DELETE /v1/admin/sessions/current` 注销当前运营会话。检查注销后凭证失效，其他独立会话保持原权限。[运营路由][admin] |
| `AuthenticateMFASetup` | 已有 | 运营人员完成有效挑战后绑定验证器并取得一次性恢复码，替换、过期和重放挑战均已验收。[运营验证器](../BACKEND.md#运营二次验证) · [上游认证][auth] |
| `AuthenticatePasswordChange` | 已有 | 运营人员用管理员签发的一次性码设置新密码。成功时撤销旧会话，跨宿主并发核销只成功一次。[运营密码](../BACKEND.md#运营密码锁定与重置) · [上游认证][auth] |
| `AddAclTemplate` | 已有 | 管理员可为资源的读、改、删操作创建模板，角色上限仍生效。[权限模板](../OPERATOR_ACCESS.md) · [上游模板][acl] |
| `UpdateAclTemplate` | 已有 | 修订匹配才可更新，变更即时作用于已引用模板的运营账号，包括已有凭证发出的新请求。[权限模板](../OPERATOR_ACCESS.md) · [上游模板][acl] |
| `ListAclTemplates` | 已有 | 管理员按模板键分页查看模板和可授予权限。[权限模板](../OPERATOR_ACCESS.md) · [上游模板][acl] |
| `DeleteAclTemplate` | 已有 | 指定修订可删除模板，仍有账号引用时返回冲突。[权限模板](../OPERATOR_ACCESS.md) · [上游模板][acl] |
| `AddUser` | 已有 | 管理员按本机 JSON 的名单创建。运营台可邀请版主或运营，附带权限模板和验证器要求。运营账号的邮箱可以省略。[运营人员](../OPERATOR_STAFF.md) · [上游运营用户][users] |
| `ResetUserPassword` | 已有 | 管理员可给较低权限运营账号签发重置码，新码替换原码，签发与兑换分别撤销运营会话。[运营密码](../BACKEND.md#运营密码锁定与重置) · [上游运营用户][users] |
| `DeleteUser` | 已有 | 可移除较低权限人员的运营身份、撤销运营会话及安全绑定。共享登录账号保留玩家角色和存档。[运营人员](../OPERATOR_STAFF.md) · [上游运营用户][users] |
| `GetUser` | 已有 | 按运营账号查角色、模板、验证器及待重置密码状态。[运营人员](../OPERATOR_STAFF.md) · [上游运营用户][users] |
| `ListUsers` | 已有 | 运营人员目录独立分页，可查看角色、模板和验证器状态。[运营人员](../OPERATOR_STAFF.md) · [上游运营用户][users] |
| `UpdateUser` | 部分 | 管理员可更改较低权限人员角色及模板并写入审计。运营账号资料编辑待补。[运营人员](../OPERATOR_STAFF.md) · [上游运营用户][users] |
| `RequireUserMfa` | 已有 | 按运营账号设置或取消强制绑定，撤销原运营会话并记录审计。[运营验证器](../BACKEND.md#运营二次验证) · [上游运营用户][users] |
| `ResetUserMfa` | 已有 | 管理员可清除较低权限运营账号的旧绑定及恢复码，撤销会话并要求重新绑定。[运营验证器](../BACKEND.md#运营二次验证) · [上游运营用户][users] |

## 玩家账号、客服和数据移交

| Console RPC | 状态 | Astra 现状及验收 |
| --- | --- | --- |
| `AddAccountNote` | 已有 | 运营可按账号新建内部备注，保留作者、时间、幂等键及操作审计。[客服备注](../BACKEND.md#运营) · [上游账号][accounts] |
| `ListAccountNotes` | 已有 | 按账号分页查询内部备注，使用独立读取权限。[客服备注](../BACKEND.md#运营) · [上游账号][accounts] |
| `DeleteAccountNote` | 已有 | 删除时核对账号和备注归属，保留请求键，审计只记录备注 ID。[客服备注](../BACKEND.md#运营) · [上游账号][accounts] |
| `BanAccount` | 已有 | `POST /v1/admin/accounts/{account}/ban` 可封禁、移除在线席位并审计。验收跨宿主和旧会话失效。[运营路由][admin] |
| `UnbanAccount` | 已有 | `DELETE /v1/admin/accounts/{account}/ban` 恢复登录资格并同步执行解除封禁。验收权限与审计。[运营路由][admin] |
| `GetAccount` | 已有 | 运营可按账号 ID 读取整合详情，按独立权限查询登录标识和第三方账号绑定。[账号和权限](../SOCIAL.md#运营账号和社交关系) · [运营经济][ops] |
| `ListAccounts` | 已有 | 运营目录支持无搜索浏览、按条件搜索与稳定游标续页。登录标识搜索由独立权限控制。删除后的记录随账号删除能力验收。[账号和权限](../SOCIAL.md#运营账号和社交关系) · [上游账号][accounts] |
| `UpdateAccount` | 部分 | 运营台可按独立权限更改正式玩家及游客的公开显示名。双宿主验证与玩家及 `MultiUpdate` 共用修订、冲突提示和幂等审计。渠道身份变更通过各自的绑定流程处理。[资料编辑](../ACCOUNTS.md#公开资料编辑) · [上游账号][accounts] |
| `DeleteAccount` | 已有 | 管理员确认指定玩家和原因后提交持久注销。即时撤销会话，后台清理可跨宿主完成。按账号 ID 查询及同请求键重试已验收。[运营注销](../ACCOUNTS.md#运营导出与注销) · [上游账号][accounts] |
| `ExportAccount` | 已有 | 管理员在运营台按玩家账号下载 v1 归档。使用同一个只读快照和字段白名单，经授权和审计后发出。[运营归档](../ACCOUNTS.md#运营导出与注销) · [上游账号][accounts] |
| `ImportAccount` | 已有 | 运营台上传并预览 v1 归档，在单事务恢复指定玩家的自有存档、角色、资产和可恢复玩法数据。验收原登录、空集覆盖、跨宿主重试和末项失败回滚。[归档导入](../ACCOUNTS.md#导入账号归档) · [上游账号][accounts] |
| `ImportAccountFull` | 已有 | 运营台从归档建立玩家及独立登录，重映射角色和农场归属。真实双宿主验收新账号登录、冲突、资产流水和审计。共享与历史数据的范围在预览展示。[归档导入](../ACCOUNTS.md#导入账号归档) · [上游账号][accounts] |
| `DeleteAccounts` | 按需 | 上游面向大范围非记录账号清除。Astra 需先确定环境、范围和恢复标准，单账号删除有独立验收。[上游账号][accounts] |
| `DeleteAllData` | 按需 | 上游为全库清除入口。Astra 有独立的开发库初始化和备份还原。生产是否提供此类操作取决于环境隔离与恢复政策。[上游配置][configrpc] · [Astra 备份][backup] |
| `Unlink` | 已有 | 运营按账号、渠道和绑定修订解除渠道身份。跨宿主验收幂等、最后登录身份保护、重绑时隔离和审计。[运营渠道解绑](../ACCOUNTS.md#运营撤销会话和解除渠道绑定) · [上游解绑][unlink] |
| `UnlinkSteam` | 已有 | Steam 使用通用解绑，验证旧的渠道登录和 GNS 席位撤销，其他登录方式和对应席位保留。[运营渠道解绑](../ACCOUNTS.md#运营撤销会话和解除渠道绑定) |
| `UnlinkCustom` | 按需 | 自定义身份渠道投入使用时，复用通用解绑并保留最后登录身份保护。[上游解绑][unlink] |
| `UnlinkDevice` | 按需 | 设备登录渠道投入使用时，按目标账号和具体设备解绑，保留该账号的其他设备。[上游解绑][unlink] |
| `UnlinkEmail` | 按需 | Astra 以邮箱作为现有身份，需明确替代登录因子和恢复路径后才可提供拆除邮箱身份。[Astra 账号路由][http] · [上游解绑][unlink] |
| `UnlinkApple` | 按需 | 随 Apple 登录启用，复用通用运营解绑。[上游解绑][unlink] |
| `UnlinkFacebook` | 按需 | 随 Facebook 登录启用，复用通用运营解绑。[上游解绑][unlink] |
| `UnlinkFacebookInstantGame` | 按需 | 随 Facebook Instant Games 登录启用，它有独立的身份类型。[上游解绑][unlink] |
| `UnlinkGameCenter` | 按需 | 随 Game Center 登录启用，复用通用运营解绑。[上游解绑][unlink] |
| `UnlinkGoogle` | 按需 | 随 Google 登录启用，复用通用运营解绑。[上游解绑][unlink] |

## 社交、频道和通知

| Console RPC | 状态 | Astra 现状及验收 |
| --- | --- | --- |
| `GetFriends` | 已有 | 运营可按指定账号和关系状态分页查询。使用独立读权限，成功查询记录账号 ID 与关系状态。[运营社交](../SOCIAL.md#运营账号和社交关系) · [上游账号][accounts] |
| `DeleteFriend` | 已有 | 运营可解除两个账号之间的好友和申请，保留玩家设置的屏蔽。双宿主验收私聊与关注撤销、审计和跨宿主重试。[运营社交](../SOCIAL.md#运营账号和社交关系) · [上游账号][accounts] |
| `AddGroupUsers` | 已有 | 运营可批量直接加入，也可批量代提交与审批。整批校验成员关系、容量、禁入和封禁，支持跨宿主幂等和审计。[公会运营](../GUILDS.md#运营写入) · [上游群组][groups] |
| `DeleteGroup` | 已有 | 管理员可解散公会，移除成员和待接受邀请。跨宿主验证原连接关闭、旧邀请失效、原频道仍可运营审核。[公会运营](../GUILDS.md#运营写入) · [上游群组][groups] |
| `DeleteGroupUser` | 已有 | 可按公会和账号移除非会长，包括已封禁的成员。撤权、幂等收据及操作审计均已验收。[公会运营](../GUILDS.md#运营写入) · [上游账号][accounts] |
| `DemoteGroupMember` | 已有 | 运营可将干部降为成员，保护当前会长。会长变更由独立的转让命令完成。[公会运营](../GUILDS.md#运营写入) · [上游群组][groups] |
| `PromoteGroupMember` | 已有 | 可提升合格成员为干部，或将会长转给合格的现有成员。每个公会保持一位会长。[公会运营](../GUILDS.md#运营写入) · [上游群组][groups] |
| `ExportGroup` | 已有 | 管理员从同一数据库快照导出公会资料和完整成员名单，网页提供 JSON 下载。[公会运营](../GUILDS.md#运营查询) · [上游群组][groups] |
| `GetGroup` | 已有 | 运营按公会 ID 读取资料和当前修订，公开加入和邀请制公会使用同一权限。[公会运营](../GUILDS.md#运营查询) · [上游群组][groups] |
| `GetMembers` | 已有 | 成员目录按账号键集分页，返回角色和加入时间。跨宿主验证续页和公会间的游标隔离。[公会运营](../GUILDS.md#运营查询) · [上游群组][groups] |
| `GetGroups` | 已有 | 运营按账号查公会及成员身份。Astra 每个账号可属于一个公会。[公会运营](../GUILDS.md#运营查询) · [上游账号][accounts] |
| `ListGroups` | 已有 | 运营可按公会名搜索、按 ID 精确定位并用稳定游标翻页。[公会运营](../GUILDS.md#运营查询) · [上游群组][groups] |
| `UpdateGroup` | 已有 | 可更新名称、简介、语言、头像、加入规则、容量和运营元数据。写入校验最新修订、容量和重名，审计元数据摘要。[公会运营](../GUILDS.md#运营写入) · [上游群组][groups] |
| `DeleteChannelMessages` | 已有 | 在指定频道按 ID 批量撤回或按 UTC 区间分批清理，返回实际撤回数和剩余提示。验证频道边界、权限、请求重试、审计和玩家端刷新。[运营聊天审核](../BACKEND.md#运营聊天审核) · [上游频道][channels] |
| `ListChannelMessages` | 已有 | 可查公共、房间、队伍、公会或指定私聊。按发送者缩小范围，浏览双向历史，清理游标所在记录后仍能翻页。私聊需额外权限。[运营聊天审核](../BACKEND.md#运营聊天审核) · [上游频道][channels] |
| `GetNotification` | 已有 | 专用读权限按编号查询收件账号、通知正文、已读及撤回时间。运营界面可核对单条记录。[运营通知](../BACKEND.md#运营公告与玩家通知) · [上游通知][notification] |
| `ListNotifications` | 已有 | 运营可跨账号或者按一个收件人按编号翻页。真实 PostgreSQL 验证跨宿主分页与权限边界。[运营通知](../BACKEND.md#运营公告与玩家通知) · [上游通知][notification] |
| `DeleteNotification` | 已有 | 管理员按编号撤回单条持久通知。通知状态、SSE 修订和脱敏审计同事务提交，源事件重放继续保留原事件键。[双宿主验收](../../../server/scripts/postgres_announcement_checks.py) · [上游通知][notification] |
| `SendNotification` | 部分 | 网页支持单账号及全服持久公告，也可向指定账号列表或全部活跃订阅发送临时消息。临时消息回执按入队连接数计，保留请求去重及权限审计。持久公告的多账号列表仍由受信 Go 批量通知覆盖。[运营页面](../BACKEND.md#运营公告与玩家通知) · [上游通知][notification] |

## 对象存储、排行榜及账务

| Console RPC | 状态 | Astra 现状及验收 |
| --- | --- | --- |
| `GetStorage` | 已有 | 独立运营读权限按集合、拥有者和键精确读取私有对象和策略。网页以原始文本保留大整数和小数。[运营存档](../DATA.md#运营存档管理) · [上游存储][console-storage] |
| `ListStorage` | 已有 | 跨拥有者按集合、键或账号筛选，返回元数据和绑定筛选的游标。双宿主以相同筛选续页，并拒绝把游标用在不同筛选上。[运营验收](../../../server/scripts/postgres_operator_storage.py) · [上游存储][console-storage] |
| `ListStorageCollections` | 已有 | 运营台展示账号有权管理的已注册集合及玩家权限和运营动作能力。[运营存档](../DATA.md#运营存档管理) · [上游存储][console-storage] |
| `ListStorageIndexes` | 已有 | 集合目录随附已提交索引的名称、JSON 路径及值类型。回归验证一台宿主注册和回填后，另一台可发现并查询。[Astra 索引][indexes] · [上游存储][console-storage] |
| `QueryStorageIndex` | 已有 | 使用已登记的类型化投影跨账号查精确值或数值区间。结果按账号和键排序分页，详情按需读取。上游索引查询语法根据实际多字段查询需求另行登记。[运营存档](../DATA.md#运营存档管理) · [上游存储][console-storage] |
| `WriteStorageObject` | 已有 | 具有写权限的运营账号按修订创建或更新对象和读写策略，变更和索引、审计、收据一起提交。双宿主验证旧修订拒绝和幂等结果。[运营验收](../../../server/scripts/postgres_operator_storage.py) · [上游存储][console-storage] |
| `DeleteStorageObject` | 已有 | 独立删除权限按当前修订删除跨账号单对象及其索引，保留可重试的收据和脱敏审计。[运营验收](../../../server/scripts/postgres_operator_storage.py) · [上游存储][console-storage] |
| `DeleteStorage` | 按需 | 先明确是否开放大范围存储清除及目标环境。按集合恢复和清除后索引一致性可在隔离库验收。[上游存储][console-storage] |
| `GetLeaderboard` | 已有 | 运营详情按榜键查独立榜的实例 ID、计分规则、排序、重置计划和限额，赛事详情按实例 ID 查。[独立榜运营](../LEADERBOARDS.md#运营管理) · [赛事榜运营](../TOURNAMENTS.md#运营排行管理) · [上游榜单][console-rank] |
| `ListLeaderboardRecords` | 已有 | 运营台可查独立榜、赛事榜及模式累计与赛季胜场。支持精确查找角色和历史分页，名次与玩家口径一致。[模式胜场](../LEADERBOARDS.md#模式胜场) · [赛事榜运营](../TOURNAMENTS.md#运营排行管理) · [上游榜单][console-rank] |
| `ListLeaderboards` | 部分 | 独立榜和赛事实例各自有运营分页目录。模式赛季有独立入口，跨三类的一体筛选待核。[独立榜运营](../LEADERBOARDS.md#运营管理) · [赛事榜运营](../TOURNAMENTS.md#运营排行管理) · [上游榜单][console-rank] |
| `DeleteLeaderboard` | 已有 | 管理员可按独立榜的实例 ID 下架，关联成绩、玩法收据和未来回调随实例删除。跨宿主重试不会删除同名新榜。[独立榜运营](../LEADERBOARDS.md#运营管理) · [上游榜单][console-rank] |
| `DeleteLeaderboardRecord` | 已有 | 当前成绩可移出独立榜或按赛事资格处理。指定关闭窗或已结算赛事可隐藏公开成绩并重新排名，同时保留原始结算与奖励证据。[独立榜运营](../LEADERBOARDS.md#运营管理) · [赛事榜运营](../TOURNAMENTS.md#运营排行管理) · [上游榜单][console-rank] |
| `GetWalletLedger` | 已有 | 运营可分页查单角色或按账号和日期合并多个角色的流水，支持具名钱包币种及精确的流水 ID。[角色资产对账](../BACKEND.md#角色资产对账) · [上游账号][accounts] |
| `DeleteWalletLedger` | 按需 | Astra 用原始流水作为对账凭据。修正余额由管理员核对后执行，并审计实际改动。流水删除取决于部署的留存策略。[角色资产对账](../BACKEND.md#角色资产对账) · [上游账号][accounts] |
| `GetPurchase` | 已有 | 运营用渠道和交易号精确查看已发货收据、精确金额及仍存在的流水。验证停用渠道和注销后的保留行为。退款和支付中状态按实际渠道接入。[Astra 查单](../BACKEND.md#运营渠道订单) · [上游购买][purchase] |
| `ListPurchases` | 已有 | `purchases.read` 可筛选渠道、账号、订单号和发货记录时间。双宿主和 Chromium 核对同一时间的翻页、金额保真和权限隔离。[Astra 查单](../BACKEND.md#运营渠道订单) · [回归](../../../server/platform/backend/operator_purchases_postgres_test.go) |
| `GetSubscription` | 按需 | 打通订阅状态后按渠道与原始交易号读取详情，验收续费、取消、退款的现状一致。[上游订阅][subscription] |
| `ListSubscriptions` | 按需 | 打通订阅状态后列出订阅并以玩家或状态过滤。验收到期、取消及续订分开查阅。[上游订阅][subscription] |

## 运行诊断、审计和扩展

| Console RPC | 状态 | Astra 现状及验收 |
| --- | --- | --- |
| `GetConfig` | 已有 | `check-config` 和按宿主读取的脱敏配置报告提供已生效的启动选项。运行时配置有独立目录。[宿主配置](../HOST_CONFIGURATION.md) · [上游配置][configrpc] |
| `GetSetting` | 部分 | 运营从运行时设置目录可读当前注册项的值。缺按名字独立获取与明确返回不存在语义。上游此处是运营设置能力，与启动配置分别维护。[Astra 运行时设置][settings] · [上游设置][console-settings] |
| `ListSettings` | 部分 | `GET /v1/admin/runtime-settings` 返回注册项、范围、生效条件、默认值和修订。上游允许按名字筛选，按所需键批读可独立验收。[Astra 运行时设置][settings] · [上游设置][console-settings] |
| `UpdateSetting` | 已有 | `PUT /v1/admin/runtime-settings/{key}` 校验注册键及边界，写入审计和修订。当前开放两个匹配设置，按各设置生效条件验收。[Astra 运行时设置][settings] |
| `GetStatus` | 部分 | 运营可列节点并分别查房间、在线人数和局内指标。上游开源宿主返回当前节点的请求率、流量、连接、Presence 和队伍等状态，Astra 仪表盘缺这些维度。分别验收宿主不可达、未就绪和指标无样本。[Astra 运营路由][admin] · [上游状态][status] · [上游本地状态][local-status] |
| `ListMatches` | 已有 | 跨宿主分页查询公开、私密和子房，按 ID、宿主、标签和人数筛选。万房只查询一次目录，单房详情按需联系权威宿主。[运营房间](../ROOM_INSPECTION.md#跨宿主房间目录) · [上游匹配][matches] |
| `GetMatchState` | 已有 | 对获准查看的单房按 epoch 读取玩法登记的诊断状态，投影在模拟循环外执行并限大小、层数和字段数。[运营房间](../ROOM_INSPECTION.md#展开状态) · [上游匹配][matches] |
| `ListAuditLogs` | 已有 | React 审计页和 `GET /v1/admin/audit` 支持按操作者、动作、目标和时间组合筛选，以十进制审计 ID 稳定翻页。[Astra 审计](../BACKEND.md#运营审计) · [上游审计][audit] |
| `ListAuditLogsUsers` | 已有 | `audit.read` 允许按显示名或 ID 查有审计历史的操作者。跨宿主核对更名、撤出运营角色、删除账号及游标绑定。网页可选择操作者后筛选。[Astra 审计](../BACKEND.md#运营审计) · [跨宿主回归](../../../server/platform/backend/operator_audit_postgres_test.go) |
| `ListApiEndpoints` | 已有 | 权限过滤的目录和 OpenAPI 来自运行中的操作注册，网页按调用权限展示输入契约。[运营接口操作](../OPERATIONS.md#运营台) · [上游 API 浏览器][explorer] |
| `CallApiEndpoint` | 等价 | 运营执行明确允许的只读操作，按领域权限和玩家范围重新授权，记录实际调用人、目标和结果审计。[运营接口操作](../OPERATIONS.md#运营台) |
| `CallRpcEndpoint` | 等价 | 同一操作登记表支持具名只读调用。网页验证了玩家目标、领域权限和审计，双宿主验证超时和未知操作。[运营接口操作](../OPERATIONS.md#运营台) · [上游 API 浏览器][explorer] |
| `GetRuntime` | 部分 | Astra 仪表盘可看已注册玩法，缺按宿主读扩展、RPC 和渠道适配的运行清单。可直接展示在用的 Go 扩展及版本。[Astra 运营路由][admin] · [上游运行时][runtime] |
| `RegisteredExtensions` | 按需 | 上游通过已注册运营路由识别 Hiro 系统。采用外部系统时再登记具体系统，通用扩展发现与 `GetRuntime` 有共用基础。[上游扩展][extensions] |
| `SatoriListTemplates` | 按需 | 外部 Satori 消息模板目录。Astra 的内部通知与运营配置已有，启用该产品或有独立模板管理需求后验收。[上游 Satori][satori] |
| `SatoriSendDirectMessage` | 按需 | 外部 Satori 用模板向指定用户投递。对照内部 `SendNotification`，单独登记模板替换、投递渠道和批量调用需要。[上游 Satori][satori] |

## Console 服务定义之外的操作入口

| 上游入口 | 状态 | 能力与验收 |
| --- | --- | --- |
| `console.go` 直接挂载的存储上传 | 缺失 | `console_storage_import.go` 提供 CSV 与 JSON 导入。Astra 有数据库备份恢复及单对象写入。补文件导入时逐条校验归属和格式，明确批次失败语义及索引一致性。[上游上传][upload] · [Astra 备份][backup] |
| `console.go` 诊断和 pprof | 部分 | 已交付按节点启用的 Go CPU 采样和 pprof 下载。双进程验证时限、权限、并发排斥、审计和报告归属。其他 Go 运行时 profile 与脚本分析仍按需。[上游 Console 挂载][console-go] · [宿主 CPU 采样](../HOST_RESOURCES.md#go-cpu-采样) |
| `StartConsoleServer` 管理地址和控制面 | 部分 | Astra 在 HTTP 服务保护运营路由，并用 `admin_origin` 设置浏览器的 CORS 许可。若与玩家端拆监听，验收只暴露选定地址、认证、配置和探活路径。[上游 Console 挂载][console-go] · [Astra 配置说明](../CONFIGURATION.md#宿主和传输) |
| `metrics.go`、`metrics_grpc_handler.go` 指标 | 部分 | Astra 出口有房间、tick、AOI、排队和奖励积压指标。补稳定路由的请求次数、耗时、字节和连接池，并验收数据库不可用时本地指标仍可读。[上游指标][metrics] · [Astra 运营路由][admin] |
| `shutdown.go` 关服 | 部分 | Astra 收到信号排空节点并关闭 HTTP，排空期间拒绝新入房。补玩法可登记且有时限的收尾。验收阻塞收尾与强制退出期间的持久回执和租约释放。[上游关服][shutdown] · [Astra 宿主][host] |
| 容器构建和数据库运维 | 部分 | Astra 有 Windows x64 构建、PostgreSQL 初始化、备份和恢复。待验收生产 Linux 或容器的构建产物、配置、网络与停止信号。不同数据库产品作为部署选择登记。[Nakama 构建][builddir] · [Astra 部署](../README.md) · [Astra 备份][backup] |

## 启动和运维配置族

此节列出 Nakama 根 `config` 结构中所有命名配置族及 Astra 对应入口。单个字段的默认值、热更新和边界还需按计划逐项核对。现有设置的语义以本仓库配置说明为准。[上游配置结构][config] · [Astra 配置说明](../CONFIGURATION.md)

| 上游配置族 | 状态 | Astra 对应与独立验收 |
| --- | --- | --- |
| `name`、`config`、`data_dir`、`shutdown_grace_sec` | 已有 | 有节点名、统一 JSON、分离的回放与效果日志路径及关服排空时间。以正确的配置文件和状态目录启动，检查路径、版本和跨节点身份。[Astra 配置][astra-config] |
| `logger` | 部分 | Go JSON 日志输出 stderr。可配置级别、输出、轮转和请求相关 ID 各自验收，并确保日志无密钥。[Astra 宿主][host] |
| `metrics` | 部分 | 运营权限下可拉取 Prometheus 文本。待明确指标监听、导出间隔、稳定标签及数据库故障时采集行为。[Astra 运营路由][admin] |
| `session` | 部分 | 玩家和运营令牌、刷新与过期已有。会话时长、按用户的实时连接策略和运营 MFA 配置未形成统一入口。[Astra 会话][session] |
| `socket` | 部分 | HTTP 和 GNS 有地址、TLS、证书、连接数和每次轮询的取包上限。每条连接的流量限制、HTTP 时限与背压策略需按各传输的语义验收。[Astra 配置][astra-config] · [Astra 网络][netcode] |
| `database` | 部分 | PostgreSQL 支持地址、账号和加密连接。连接池限额与寿命目前在代码设置，可按部署预算独立配置并以压力验收。[Astra 配置说明](../CONFIGURATION.md#postgresql-连接) · [Astra 连接池][store] |
| `social`、`google_auth` | 按需 | Steam 可配置。其余登录或社交提供方随发行渠道接入，检查密钥加载、绑定规则与撤销。[Astra 渠道][platforms] |
| `runtime` | 按需 | Astra 在启动时组装 Go 和 C++ 玩法。若引入额外运行时，登记模块搜索路径、资源额度、事件队列和隔离策略各项。[Astra 宿主][host] · [上游配置结构][config] |
| `match` | 部分 | 可配固定 tick、频率、容量和入站队列。待细分玩法钩子执行预算、限时关房及跨宿主的调度公平。[Astra 房间配置](../CONFIGURATION.md#房间频率和容量) |
| `tracker` | 部分 | Astra 有按账号心跳、房间席位和 SSE 主题。待盘点 Presence 队列额度、任意流注册与过载时的行为。[Astra SSE][live] |
| `console` | 部分 | 有运营分级权限和按来源登录限流。待核运营监听、授权模板、会话时长及账号失败锁定策略。[Astra 运营路由][admin] |
| `leaderboard` | 部分 | 每个模式可配赛季并记录胜场。上游的排名缓存开关与待处理任务额度按通用榜单扩展逐项验收。[Astra 榜单][leaderboard] |
| `matchmaker` | 部分 | 有每玩法票据上限和独立搜索预算、票据有效期、可配置等待阶段及队列监控。调度宿主按统一间隔尝试各模式。[Astra 运行时设置][settings] · [队列监控](../MATCHMAKING.md#队列监控) |
| `iap`、`satori` | 按需 | Steam 可核验一次购买，其他渠道和 Satori 外部产品分别登记。验收密钥、交易幂等和异步通知生命周期。[Astra 渠道][platforms] |
| `storage` | 部分 | 有集合及字段索引配置、数据容量限制。开放通用多条件检索时应验证索引选择与重建开关。[Astra 索引][indexes] |
| `mfa` | 缺失 | 缺运营 MFA 注册和恢复的配置。验收各环境密钥分离、恢复码生命周期和强制启用范围。[上游认证][auth] |
| `party` | 部分 | 有队伍和组队匹配。可配置跨队政策、开放队发现和队级权限扩充随队伍功能独立验收。[Astra 队伍][parties] |
| `limit` | 按需 | 上游迁移命令的批次限制。Astra 发布前以单一 v1 完整结构初始化，按 PostgreSQL 建库与恢复交付验收。[Astra 数据文档](../DATA.md#开服后的变更顺序) |

[console]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/console/console.proto#L79
[auth]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_authenticate.go
[acl]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_template.go
[users]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_user.go
[accounts]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_account.go
[unlink]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_unlink.go
[groups]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_group.go
[channels]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_channel.go
[notification]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_notification.go
[console-storage]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_storage.go
[console-rank]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_leaderboard.go
[purchase]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_purchase.go
[subscription]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_subscription.go
[configrpc]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_config.go
[console-settings]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_setting.go
[status]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_status.go
[local-status]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/status_handler.go
[matches]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_match.go
[audit]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_audit.go
[explorer]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_api_explorer.go
[runtime]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_runtime.go
[extensions]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_extensions.go
[satori]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_satori.go
[console-go]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console.go#L215
[upload]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_storage_import.go
[metrics]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/metrics.go
[shutdown]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/shutdown.go
[builddir]: https://github.com/heroiclabs/nakama/tree/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/build
[config]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L475
[admin]: ../../../server/platform/backend/http_admin.go
[adminstore]: ../../../server/platform/backend/admin.go
[host]: ../../../server/cmd/astra/main.go
[ops]: ../../../server/platform/backend/http_operations_economy.go
[backup]: ../../../server/scripts/postgresql_backup.py
[platforms]: ../../../server/platform/backend/platforms.go
[http]: ../../../server/platform/backend/http.go
[social]: ../../../server/platform/backend/http_social.go
[guild]: ../../../server/platform/backend/guilds.go
[notices]: ../../../server/platform/backend/notifications.go
[storage]: ../../../server/platform/backend/storage.go
[indexes]: ../../../server/platform/backend/storage_index.go
[leaderboard]: ../../../server/platform/backend/http_leaderboards.go
[tournament]: ../../../server/platform/backend/tournaments.go
[check-config]: ../../../server/cmd/astra/check_config.go
[settings]: ../../../server/platform/backend/runtime_settings.go
[astra-config]: ../../../server/cmd/astra/config.go
[session]: ../../../server/platform/backend/auth.go
[netcode]: ../../../server/platform/core/netcode/server.go
[store]: ../../../server/platform/backend/store.go
[live]: ../../../server/platform/backend/live.go
[parties]: ../../../server/platform/backend/http_parties.go
