# 好友关系与账号查询

平台的好友关系、申请和屏蔽按账号保存到 PostgreSQL，跨房间和宿主共享。Godot 试玩的「好友」页可以连续翻页、查找二度推荐及多选操作。Astra 的玩家关系规则见 [好友需求](../requirements/FRIENDS.md)。[社交实现](../../server/platform/backend/social.go)

## 玩家接口

| 请求 | 行为 |
| --- | --- |
| `POST /v1/social/accounts/lookup` | 用 `account_ids` 批量读已知玩家的公开资料。 |
| `GET /v1/social/relations?state=friend` | 查看一种关系。`friend` 是已接受的好友，`incoming` 是收到的待处理申请，`outgoing` 是发出的待处理申请，`blocked` 是本人设置的屏蔽。 |
| `GET /v1/social/friends/suggestions` | 查看好友的好友。多个共同好友指向同一账号时只返回一条。 |
| `POST /v1/social/friends/requests` | 批量发送申请。收到对方申请后，用原有的 `POST /v1/social/friends/{account}/accept` 明确接受。 |
| `PUT /v1/social/friends/{account}/metadata` | 为已接受的好友关系整份替换本人一侧的 JSON 对象，成功返回 204。 |
| `DELETE /v1/social/friends` | 批量解除好友或清理双方之间的待处理申请。解除本人屏蔽继续使用 `DELETE /v1/social/blocks/{account}`。 |
| `POST /v1/social/blocks` | 批量设置屏蔽，同时清理相关好友关系和待处理申请。 |

批量查询接收 1 至 64 个账号 ID，并按首次出现的顺序返回 `id`、`display_name` 和 `online`。重复 ID 只返回一次。双方任一方向有屏蔽时，该资料与不存在、正在注销、已封禁或运营账号一样会从结果中省略。找回邮箱、用户名和第三方标识属于私有身份数据。昵称搜索仍通过 `GET /v1/social/accounts?name=...`。C# 使用 `LookupPublicAccountsAsync`，受信 Go 使用 `Store.LookupPublicAccounts`。[双宿主验收](../../server/platform/backend/social_directory_postgres_test.go)

两种关系列表按账号 ID 顺序分页，`limit` 默认 32，可设为 1 至 100。用 `after` 传回 `next_cursor`，并保留原查询的账号和关系类型。每页读取请求时的数据库状态。关系接口返回 `relations`，每项包含 `account`、`state`、`created_at`，待处理申请还带 `request_id`。只有已接受的好友关系返回实际在线状态。推荐接口返回 `suggestions`，只提供账号 ID 和昵称用于发现，`online` 固定为 `false`。推荐排除本人、直接好友、互有申请或屏蔽的账号，以及当前遭全服封禁的账号。[关系查询实现](../../server/platform/backend/social_directory.go)

三个批量写入接口都接收 `{"account_ids":[…]}`，每批提交 1 至 64 个 ID，重复 ID 合并，成功返回 204。任一目标缺失或触发权限、屏蔽及数量约束时，整批撤回。已有待处理申请时返回 409，原申请与通知保留。解除好友和屏蔽会删除双方间的在线关注并撤销私聊权限。[批量回归](../../server/platform/backend/social_batches_postgres_test.go)

Astra 玩法用玩家等级 5 级作为好友列表、好友写入及在线关注的准入条件。申请者身处秘境时，单人和批量解除操作均返回 409，并保持现有关系。具体秘境模式由玩法装配提供，服务端在关系事务内检查该账号的有效席位。[玩法准入回归](../../server/game/player_social_postgres_test.go)

C# SDK 提供 `SocialRelationsAsync`、`FriendSuggestionsAsync`、`RequestFriendsAsync`、`RemoveFriendsAsync` 和 `BlockAccountsAsync`。[SDK 双宿主验收](../../client/network/Astra.Network.Tests/SocialDirectoryChecks.cs)

受信 Go 扩展可调用 `Store.SocialRelations`、`Store.FriendSuggestions`、`Store.RequestFriends`、`Store.RemoveFriends` 和 `Store.BlockAccounts`。HTTP 层负责根据当前会话确定账号，直接调用 Store 的宿主代码负责确认操作者身份。[查询实现](../../server/platform/backend/social_directory.go) · [写入实现](../../server/platform/backend/social_batches.go)

### 私有好友元数据

每段好友关系为双方各保存一个私有 JSON 对象。发起方提交例如 `{"metadata":{"group":"探索队"}}`，用 `{"metadata":{}}` 清空本人一侧。对象输入及 PostgreSQL 规范化后的表示各限 4 KiB，最多嵌套 60 层。仍在申请、已经解除或存在屏蔽的关系返回 `404 not_found`。解除或屏蔽会删除双方的对象，重新添加好友从空对象开始。

`GET /v1/social/relations?state=friend` 与本人账号归档只提供当前账号自己一侧的 `metadata`。常规运营关系目录继续提供关系状态、名称和 ID。C# 使用 `BackendSocialRelation.Metadata` 和 `SetFriendMetadataAsync`，受信 Go 扩展使用 `Store.SetFriendMetadata`。[双宿主隐私和删除竞态验收](../../server/platform/backend/friend_metadata_postgres_test.go)

## 聊天频道成员流

通过 `GET /v1/chat/{scope}/{channel}/presence/live` 持当前玩家访问令牌打开一条 SSE，即加入该频道的成员名单。已有的聊天历史、发送和消息订阅分别使用原入口。关闭成员流时离开该频道。

| 频道 | `channel` | 加入条件 |
| --- | --- | --- |
| `world` | `global` | 当前玩家主动订阅。 |
| `direct` | 对方账号 ID | 双方仍为好友且关系未被屏蔽。 |
| `party` | 队伍 ID | 当前玩家是该队伍成员。 |
| `guild` | 公会 ID | 当前玩家是该公会成员。 |
| `room` | 房间 ID | 同时传 `character_id`，该角色属于当前账号且有实际连接的 UDP 席位。 |

`hidden=true` 可接收名单但不出现在其他订阅者的列表中。每个槽记录一个游戏会话。同一账号的两个登录会话可以分别出现。成员只公开频道内的临时 `id`、`account_id` 和 `display_name`。

| SSE 事件 | 数据 |
| --- | --- |
| `snapshot` | `{self,members}`。`self` 表示当前参与会话，`members` 是当前可见的完整名单。 |
| `members` | `{joins,leaves}`。两项都是带成员 ID、账号 ID 和昵称的对象数组。加入项也可更新同 ID 的昵称。 |
| `revoked` | `{}`，随后关闭连接。会话失效、失去频道权限或旧连接被接管时触发。 |

客户端收到 `snapshot` 后替换名单，随后按成员 ID 应用增量。重新连接仍使用有效的原游戏会话及原频道归属时，可接管未到期的旧成员租约并保留成员 ID。原流的关闭和续租都经过所有者校验。退队、退公会后重新加入使用新的归属，旧流无法恢复。房间实例或实际 UDP 连接变更后也需重新订阅。SSE 断开时可清空本地名单并重新建立流。[C# SDK](../../client/network/Astra.Network/BackendClient.ChatPresence.cs)

租约每八秒续期、二十四秒到期。宿主通过同一频道共享名单查询，复用 PostgreSQL 实时主题和可选 Redis 提示。房间宿主按实际连接变化发提示，周期校验补足遗漏。暂时无法查询房间时等待下一次成功校验。相关测试覆盖隐藏观看、离开、重连、会员资格失效、租约到期及远端短故障恢复。[双宿主频道回归](../../server/platform/backend/chat_presence_postgres_test.go) · [房间连接回归](../../server/platform/backend/chat_presence_room_postgres_test.go)

### 聊天消息实时投递

在成员流上添加 `delivery=persistent` 或 `delivery=temporary` 后，`snapshot` 还返回本连接的 `subscription_id` 和所选 `delivery`。两种模式都能接收已授权的持久和临时消息。模式决定用该连接发出的消息如何保存，值在连接生命周期内固定。

发送使用 `POST /v1/chat/{scope}/{channel}/presence/messages`，请求头传 `Idempotency-Key`，正文传 `{"subscription_id":"…","body":"…"}`。房间同时在查询参数传 `character_id`。服务端校验当前游戏令牌、订阅归属和频道权限。持久发送返回 `{"persistent":true,"message_id":…}`。临时发送返回 `{"persistent":false,"sequence":…}`，同一请求在原连接上可在一分钟内去重。两种模式合计每账号每分钟最多发送 40 条。

`messages` 事件载荷为 `{"messages":[{"sequence":…,"persistent":…,"message":{…}}]}`。每个频道按提交顺序递增，同一连接可收到多个事件的批次。每条包含发送者、昵称、频道、创建时间和正文。临时消息的 `message.id` 为 0，不能编辑、撤回，也没有离线补发、聊天历史或私聊收件箱通知。持久聊天的发送、历史、编辑和撤回仍可走原接口。持久消息创建也投递到这个新流，后续编辑和撤回沿用原有变更提示与历史刷新。

服务端只向发送时选中的频道订阅投递，在输出前重新检查当前游戏会话、频道归属、屏蔽关系和房间连接。重新连接会获取新的订阅 ID。临时转发最多保留最近 64 条、有效期十秒，缓慢的订阅或暂时故障可能产生序号缺口。单条最多覆盖 4096 个订阅，超过上限时拒绝临时发送，持久发送继续保存到历史。Redis 提示不可用时由 PostgreSQL 轮询接续。备份排除短期投递数据和临时发送收据。

C# 使用 `ChatChannelLiveAsync`、`SendChatChannelAsync` 和 `BackendChatPresenceUpdate.Messages`。真实 PostgreSQL 验证双宿主的混合顺序、同会话接管、屏蔽和队伍撤权，以及房间传输连接换代后的权限。真实 Redis 验证提示与失效回退，C# 独立进程验收临时私聊及持久历史隔离。[协议验收](../../server/platform/backend/chat_live_postgres_test.go) · [Redis 和 SDK 验收](../../server/platform/backend/chat_live_sdk_postgres_test.go)

## 运营账号和社交关系

| 请求 | 权限与行为 |
| --- | --- |
| `GET /v1/admin/accounts?search=&after=&limit=` | `accounts.read`。按账号 ID 顺序浏览，返回 `accounts` 和可选的 `next_cursor`。可用昵称片段或完整 ID 搜索。`accounts.identity` 允许按完整用户名搜索。 |
| `GET /v1/admin/accounts/{account}` | `accounts.read`。返回 `account`，持有 `accounts.identity` 时包含用户名和已设置邮箱的验证状态。`characters.read` 控制 `characters` 角色列表，`acl.manage` 控制权限模板字段。 |
| `GET /v1/admin/accounts/{account}/relations?state=friend&after=&limit=` | `accounts.social.read`。按选中账号和关系类型分页。查询审计记录账号 ID 和关系类型。 |
| `DELETE /v1/admin/accounts/{account}/relations/{other}` | `accounts.social.write`。请求正文提交 `reason`，请求头带 `Idempotency-Key`。移除双方好友关系和待处理申请，保留玩家自己设置的屏蔽。 |

账号列表只返回账号 ID、昵称、角色、创建时间、游戏在线状态及有值时的封禁时间。列表游标和原运营账号、搜索条件、身份搜索权限绑定。角色资产、客服备注和公会使用各自的权限。客服备注的 `id` 使用十进制字符串，便于浏览器无精度损失地续页和删除。

同一运营账号用原请求键和原因跨宿主重试解除操作时，返回原收据。即使两名玩家已经重新建立好友关系，原请求也只执行一次。操作和审计同事务提交。删除好友关系时，同一事务更新这对账号的私聊频道修订，唤醒各宿主对已建立连接的权限校验。好友专属的在线关注和私聊访问随原好友关系撤销。[运营实现](../../server/platform/backend/operator_accounts.go) · [真实双宿主验收](../../server/scripts/postgres_operator_accounts.py)
