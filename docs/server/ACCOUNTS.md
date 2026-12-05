# 玩家账号与邮箱

玩家账号、角色、存档及资产都以 PostgreSQL 中的稳定账号 ID 或角色 ID 关联。登录和绑定在通用服务端执行，玩法层使用已经授权的账号及角色。玩家 HTTP 会话仍使用相同的访问令牌、刷新令牌与 `game` 范围。[账号与角色接口](BACKEND.md#账号角色和入房)

## 注册和试玩开通

玩家使用用户名和密码登录。用户名去掉首尾空白并统一为小写，允许 3 至 32 个英文字母、数字、下划线、点或连字符。游戏内显示昵称。邮箱可以在注册或开通时选填，验证归属后可用来收取密码重置码。运营人员按权限查看用户名和验证状态。

用户名由 PostgreSQL 唯一约束保证。大小写不同的同一个名字只会注册成功一次，其他请求返回 `409 username_taken`。

| 请求 | 输入 | 结果 |
| --- | --- | --- |
| `POST /v1/accounts` | `username`、`display_name`、`password`，可选 `email` | 自助注册开放后可用。在同一事务创建账号、主角和唯一的玩家存档。 |
| `POST /v1/sessions` | `username`、`password`，确认接管时带 `replace_session` | 签发游戏会话，已有活跃会话时要求确认。 |
| `POST /v1/admin/accounts` | `accounts.create`、注册字段、`reason` 和 `Idempotency-Key` 请求头 | 执行相同的初始化并写入审计，返回 `account` 与主角 `character`。 |
| `GET /v1/player-save` | 当前游戏会话 | 返回本账号的主角 ID、世界 ID、世界等级、进度和主角在主地图的保存位置。 |
| `GET /v1/quests` | 当前游戏会话 | 返回接取和参与状态、当前节点和完成记录。新角色创建时自动接取并进入新手教程。 |

首轮试玩只开放运营开通接口。运营填写昵称、用户名和初始密码，再把游戏服务地址和凭据交给玩家。首次开始游戏进入教程。主角模板和出生点由玩法目录提供，开通重试沿用原请求键时返回原回执。[账号需求](../requirements/ACCOUNTS.md) · [玩家存档的数据归属](DATA.md#玩家存档) · [新手教程](../requirements/QUESTS.md#新手教程) · [注册与存档验收](../../server/game/player_save_postgres_test.go)

## 运营重置试玩密码

在运营台打开玩家详情的「登录与安全」，使用「重置玩家密码」填写新密码和处理原因，再确认操作。接口为 `POST /v1/admin/accounts/{account}/player-password`，提交 `password`、`reason` 及 `Idempotency-Key`。具备 `accounts.password` 的运营会话可为其有权管理的用户名玩家执行该操作。重置可在未配置 SMTP 的环境使用。

新密码、原会话与席位凭据撤销、旧重置码失效及操作审计同事务提交。玩家用新密码登录原账号和原存档。相同请求重试保留结果，重复使用请求键改成另一份内容会被拒绝。审计记录操作者、目标和理由。[试玩账号回归](../../server/platform/backend/operator_account_provision_postgres_test.go)

## 双设备接管

用户名和密码校验成功后，若有仍在线的游戏会话或可续接的原席，`POST /v1/sessions` 返回 `202` 和 `confirm_session`。客户端取消时保留原设备的会话。玩家确认后，客户端用同一个用户名和密码重新提交，并把 `confirm_session` 填入 `replace_session`。如果其间已有另一设备确认接管，服务器要求重新确认当前会话。

确认成功返回 `201` 和新的访问、刷新令牌。旧令牌立即失效。存在可续接的原席时，响应额外包含 `handoff`，字段为 `room_id`、`character_id`、`resume_token`。新设备持新令牌向原席宿主查询接入地址，可用原席时以新凭据继续游戏。有效的大厅会话以在线心跳判断，有效的断线席位以房间原来的恢复期限判断。组队匹配按每位玩家的在线会话发席。[原席和恢复期限](PLAYER_WORLDS.md#断线与宿主更替)

`GET /v1/rooms/{room}/session-handoff/{character}` 返回当前接入信息。已经入场的角色使用 `handoff.resume_token` 接回原 Actor。尚未使用的预留席位会轮换入场票，响应含 `ticket`，客户端以新票首次入场。两种凭据沿用原期限。待抵达的来访和秘境回程随新会话续办，当前目标仍可用时保留原落点。[交接阶段](../requirements/COMMON_RULES.md#目标世界和落点)

## 按 ID 批量读取账号

受信 Go 服务可调用 `Store.LookupAccounts`。运营接口 `POST /v1/admin/accounts/lookup` 要求 `accounts.read`，请求为 `{"account_ids":["id-a","id-b"]}`。每次最多传 64 个 ID，结果 `accounts` 按第一次出现的顺序去重，跳过不存在或进入删除流程的账号。封禁账号仍可查询，空列表返回空数组。

有 `accounts.identity` 的运营账号可以看到用户名及适用的邮箱验证状态。有 `acl.manage` 时可以看到账号的运营权限模板。[双宿主 PostgreSQL 验证](../../server/platform/backend/account_lookup_postgres_test.go)

## 公开资料编辑

平台账号上的公开字段为 `display_name`。显示名会去掉首尾空白，限 1 至 32 个 Unicode 字符，可以同名。Astra 的公开资料卡另提供头像、头像框、背景、称号、签名、生日月日、展示柜和角色详情。[Astra 资料卡接口](GAMEPLAY_DESIGN.md#玩家资料卡)

| 请求 | 入参 | 结果 |
| --- | --- | --- |
| `GET /v1/accounts/me` | 当前游戏会话 | 返回账号资料和十进制字符串 `profile_revision`。C# SDK 使用 `AccountAsync`。 |
| `PATCH /v1/accounts/me` | `display_name`、上次读取的 `profile_revision` 作为 `revision`、`Idempotency-Key` 请求头 | Astra 玩家改名扣一件已到账的改名道具，返回账号资料与修订。C# SDK 使用 `UpdateDisplayNameAsync`，重试传入同一请求键。 |
| `GET /v1/admin/accounts/{account}` | `accounts.read` | 账号详情包含 `profile_revision`。用户名和邮箱验证状态按 `accounts.identity` 授权。 |
| `PATCH /v1/admin/accounts/{account}/profile` | `accounts.profile.write`、`display_name`、`revision`、`reason` 及 `Idempotency-Key` 请求头 | 返回 `account_id`、`display_name` 和 `profile_revision`，每个操作写入一条审计。已封禁的玩家账号也可以作为目标。 |

玩家编辑、运营编辑和受信的 `MultiUpdate` 使用同一个资料修订。显示名变化时修订递增，同名写入保持原修订。新的请求使用旧修订会返回 409，重新读取后再确认修改。玩家和运营都可用原请求键重试，得到原回执。已有游戏和房间会话可以继续使用。[跨宿主并发及审计回归](../../server/platform/backend/account_profile_postgres_test.go)

## 游客能力

游客是用设备保存的随机密钥登录的轻量账号。通用平台仍可供其他项目选装游客登录和转正。Astra 的玩家入口只接受正式账号。[平台游客验收](../../server/platform/backend/guest_auth_postgres_test.go)

## 邮箱所有权验证

邮箱验证在登录后发起。启用同一份 JSON 的 `smtp.enabled` 后，接收玩家请求的宿主可通过 STARTTLS 发验证邮件。普通注册可以在未配置邮件服务的环境使用。验证状态只适用于当前绑定地址。

| 请求 | SDK | 结果 |
| --- | --- | --- |
| `GET /v1/accounts/email-verification` | `EmailVerificationAsync` | `available` 表示本宿主可以发信且账号已绑定邮箱。`verified` 和可选的 `verified_at` 表示当前地址的验证状态。 |
| `POST /v1/accounts/email-verification/requests` | `RequestEmailVerificationAsync` | 接收发送请求后返回 204。邮件由后台发送。宿主未配置邮件服务时返回 `503 email_verification_unavailable`。 |
| `POST /v1/accounts/email-verification` | `ConfirmEmailAsync` | 提交 `{ "code": "邮件中的验证码" }`。成功为 204，无效、过期或账号不匹配时返回 `400 invalid_email_verification_code`。 |

三个接口都要求当前玩家会话。每个地址的发送间隔为一分钟，验证码有效期为 20 分钟，同一账号只接受最新的一条。发件节点和确认节点可以不同。确认成功后，在验证码有效期内可以安全重试并保留首次确认时间。邮箱地址改变时旧验证码和旧确认状态立即失效。验证码以摘要存储。

Godot 登录后在「玩家面板 → 账号」验证邮箱。运营详情只展示邮箱验证状态。邮箱投递使用测试发送器验证收件人和验证码，真实 SMTP 中继由部署配置提供。[跨宿主验证邮件](../../server/platform/backend/email_verification_postgres_test.go) · [Windows C# 联测](../../server/scripts/postgres_scenarios.py)

## 自助导出与删除

导出和首次提交注销申请需要本人的会话及当前密码。自助注销默认关闭，开放时通过网页玩家中心调用下列注销和恢复接口。

| 请求 | C# SDK | 结果 |
| --- | --- | --- |
| `POST /v1/accounts/me/export` | `ExportAccountDataAsync` | 下载 `astra-account-v1.json`，其 `format_version` 为 1。 |
| `DELETE /v1/accounts/me` | `DeleteAccountAsync` | 提交本人账号 ID `confirm_account_id` 和 `deletion_key`。HTTP 202 和 `cooldown` 表示进入 30 天冷却。 |
| `GET /v1/account-deletions/current` | `AccountDeletionAsync` | 通过 `Authorization: Bearer <deletion_key>` 查询。响应包含状态、申请和可清理时间，以及已经发生的取消或完成时间。回执键未知或结案满 30 天返回 404。 |
| `POST /v1/account-deletions/current/cancel` | `CancelAccountDeletionAsync` | 凭回执键和现有密码取消。成功为 `cancelled`，过期或被运营加速后返回 409。 |

导出从一次 PostgreSQL 只读快照读取本人资料、角色、存档、对象、资产、成绩、社交关系、自己发出的消息和个人通知。字段按白名单选取，登录密钥、渠道收据原文、运营备注与别人发来的私聊正文不在归档内。玩法可在同一快照附加 `game_data`，包含个人世界和主角存档、个人探索掉落、自己的农场操作与自有农场的作物状态。快照超过数据预算时返回 `413 account_export_too_large`，没有部分下载。[平台归档格式](../../server/platform/backend/account_export.go) · [玩法归档格式](../../server/game/account_data.go)

提交前用 `CreateAccountDeletionKey()` 生成并保存随机回执键。服务端保存其摘要。请求提交的事务暂停登录、撤销游戏会话和刷新令牌，并发布房间准入撤销。冷却期保留账号和存档。取消后使用新会话重新登录，旧会话及席位保持失效。申请到期进入 `pending`，后台回收剩余席位和自有房间后在事务中删除账号；其他宿主可接手重试。[冷却、取消和后台接手回归](../../server/platform/backend/account_deletion_worker_postgres_test.go)

队伍与公会有其他成员时会移交所有权。其他玩家的聊天、资产和同次战斗的延迟发奖继续有效。实际删除时仅保留订单的账号和角色关联。好友关系、角色、关联审计及订阅身份绑定随账号清除。后台保留无法按账号检索的去重摘要与限期回执。备份和房间录制遵循各自的保留流程。[数据库回归](../../server/platform/backend/account_delete_store_postgres_test.go) · [C# 双宿主接口验收](../../client/network/Astra.Network.Tests/AccountDataChecks.cs)

## 运营撤销会话和解除渠道绑定

运营人员可以查询、断开或撤销自己有权管理的玩家登录，也可以管理玩家的渠道绑定。`GET /v1/admin/accounts/{account}/platform-identities` 使用 `accounts.identity`，列出渠道、外部 ID、已启用状态和绑定修订。查询渠道绑定时写入运营审计。

`DELETE /v1/admin/accounts/{account}/platform-identities/{provider}` 使用 `accounts.identity.unlink`。提交 `reason`、查询得到的 `revision` 和 `Idempotency-Key`。解绑会撤销该渠道产生的会话与对应房间席位，密码会话以及源自密码会话的席位继续有效。无法解除账号的最后一种登录方式。同一请求键的重试返回原收据。

下面的路径都以 `/v1/admin/accounts/{account}/game-sessions` 开头。写入接口要求在 JSON 中提交 `reason`，并在请求头提交 `Idempotency-Key`。操作和审计随同一个事务提交，相同请求的重试返回原收据。

| 请求 | 权限 | 结果 |
| --- | --- | --- |
| `GET`，可带 `limit` 和 `after` | `accounts.sessions.read` | 列出有效游戏登录。每页默认 32 条，最多 100 条。继续读取使用返回的 `next`。短期访问令牌已过期但仍可刷新的登录也会显示。 |
| `POST /{session}/disconnect` | `accounts.sessions.disconnect` | 结束此次捕获的 SSE 和房间 GNS 连接。`sse`、`gns` 是捕获数量。原登录凭据与房间重连资格仍可用，使用原请求键重试会保留随后建立的连接。某个宿主无法完成捕获时返回 503，可以重试。 |
| `POST /{session}/revoke` | `accounts.sessions.revoke` | 撤销该次登录的令牌，并回收绑定到它的入场凭据、重连资格和房间席位。`revoked_sessions` 统计这次首次撤销的登录，其它登录以及账号级代领席位继续有效。已退出但仍有关联席位的登录也可以按 ID 撤销。 |

单次登录只暴露 `session_id`、可选的 `platform`、创建时间、访问及刷新凭据的到期时间、`sse_connections` 和 `rooms`。`rooms` 的每项含 `room_id`、`character_id` 和 `node_id`，只显示绑定到该次登录且已完成实时握手的房间连接。最多查看 64 个持有效租约的宿主，超出查询预算或有宿主未响应时，`connections_complete` 为 `false`，`unavailable_nodes` 列出已知无法响应的节点。在游戏中移动、退出或重连时，活跃连接随时可能变化。[双宿主 HTTP/SSE 回归](../../server/platform/backend/operator_game_sessions_postgres_test.go) · [Windows GNS 回归](../../server/platform/backend/realtime_disconnect_gns_windows_test.go)

`POST /v1/admin/accounts/{account}/game-sessions/revoke` 使用 `accounts.sessions.revoke`，提交 `reason` 和 `Idempotency-Key`。所有旧游戏令牌、相关排队资格和房间准入代次失效。玩家可以重新登录与领票。通用服务支持受信队伍按账号为成员代领的席位，这类席位由该成员的全会话撤销处理。Astra 的组队匹配为每位成员绑定游戏会话。运营登录使用独立作用域。宿主在主动通知失败时按持久修订分批完成清理。[跨宿主回归](../../server/platform/backend/operator_account_security_postgres_test.go)

## 运营导出与注销

管理员以运营会话处理指定玩家账号。导出使用 `accounts.export`，提交注销和查询回执使用 `accounts.delete`。已封禁的玩家也可以处理。运营人员的账号和自身账号通过运营人员管理流程处理。

| 请求 | 请求内容 | 结果 |
| --- | --- | --- |
| `POST /v1/admin/accounts/{account}/export` | JSON 字段 `reason` | 下载同一格式的 v1 归档。下载响应禁止缓存，记录操作者、目标、原因和版本。 |
| `DELETE /v1/admin/accounts/{account}` | `confirm_account_id` 必须等于路径账号 ID，同时提交 `reason` 和 `Idempotency-Key` 请求头 | 返回 HTTP 202、当前清理状态和随机 `receipt`。相同操作者、原请求键和参数可跨节点重试，参数变化返回 409。 |
| `GET /v1/admin/accounts/{account}/deletion` | 目标账号 ID | 查询仍关联目标账号的进行中申请。 |
| `GET /v1/admin/account-deletions/{receipt}` | 运营操作返回的回执 | 以随机回执查询清理完成情况，结案满 30 天过期。 |

运营注销提交时撤销游戏会话并从账号目录移除该账号。后台立即可以领取清理任务，已有自助申请的账号同时结束冷却。结案以随机回执查询，已删除账号的关联审计随清理事务移除。运营导出在读取快照时和写审计前分别校验原会话与目标，导出内容由同一字段白名单控制。[运营台操作](../admin/README.md) · [真实双宿主验收](../../server/scripts/postgres_operator_accounts.py)

## 导入账号归档

管理员持运营会话和 `accounts.import` 权限可导入当前 v1 JSON 归档，单份文件上限为 40 MiB。在运营台先预览归档，再填写原因和目标资料。预览列出可恢复的角色、存档对象、钱包、物品、玩家存档及其它玩法数据，以及归档中仅供查阅的章节。

| 请求 | 附加字段 | 结果 |
| --- | --- | --- |
| `POST /v1/admin/accounts/import/preview` | `archive` | 校验格式、注册的角色模板、存档规则、权限和资产数量，返回各章节数量。 |
| `POST /v1/admin/accounts/{account}/import` | `archive`、`reason`、与路径一致的 `confirm_account_id` | 覆盖指定玩家的自有存档集合及匹配角色的可恢复数据。目标仍有房间、席位或进行中的匹配时返回 `409 account_import_active`。 |
| `POST /v1/admin/accounts/import` | `archive`、`reason`、新的 `username` 与 `password`，可选 `email` | 创建可用用户名和密码登录的新玩家。账号、角色和农场使用新的 ID。 |

两个写入接口均使用 `Idempotency-Key`，返回目标账号 ID、归档角色到目标角色的 ID 映射，以及已恢复的存档对象数量。原请求可跨宿主重试。更换归档、原因或新账号凭据后复用原键会返回 409。审计保留操作者、目标、原因、归档摘要和数量。

覆盖时用目标名下的原角色 ID 优先匹配，再按名称和模板匹配。未匹配的归档角色生成新 ID，目标账号仍用原凭据登录。玩家存档沿用目标账号的世界归属，主角引用映射到恢复后的角色。自有存档对象按归档替换。保存和索引修订使用目标端的新值。`wallets` 中每项是 `{"character_id":"…","currency":"gold","balance":25}`。导入对匹配角色恢复每种货币及道具的归档余额，清除归档中缺失的币种余额，并为净增减写入新的资产流水。预览的 `wallets` 计数按角色和币种计算。[钱包数据规则](DATA.md#钱包与资产流水)

当前玩法恢复可重映射自有农场作物。目标农场现有访客作物保留，重叠地块触发整笔回滚。历史支付、奖励、交易、榜单、社交、聊天和通知随归档可查阅，归档中的身份与历史记录不参与登录、结算或权益发放。角色、资产、存档、玩法恢复和审计在同一个 PostgreSQL 事务提交。[双宿主验收](../../server/scripts/postgres_operator_accounts.py) · [事务回滚](../../server/platform/backend/operator_account_import_postgres_test.go) · [农场恢复](../../server/game/account_import_postgres_test.go)
