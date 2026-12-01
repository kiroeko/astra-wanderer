# 玩家账号与邮箱

玩家账号、角色、存档及资产都以 PostgreSQL 中的稳定账号 ID 或角色 ID 关联。登录和绑定在通用服务端执行，玩法层使用已经授权的账号及角色。玩家 HTTP 会话仍使用相同的访问令牌、刷新令牌与 `game` 范围。[账号与角色接口](BACKEND.md#账号角色和入房)

## 注册和试玩开通

玩家使用用户名和密码登录。用户名去掉首尾空白并统一为小写，允许 3 至 32 个英文字母、数字、下划线、点或连字符。游戏内显示昵称。邮箱可以在注册或开通时选填，验证归属后可用来收取密码重置码。运营人员按权限查看用户名和验证状态。

| 请求 | 输入 | 结果 |
| --- | --- | --- |
| `POST /v1/accounts` | `username`、`display_name`、`password`，可选 `email` | 注册玩家账号。随后可以登录，并从可用模板创建角色。 |
| `POST /v1/sessions` | `username`、`password` | 签发游戏会话。 |
| `GET /v1/admin/accounts/starter-templates` | `accounts.create` | 返回可直接创建的初始角色模板。 |
| `POST /v1/admin/accounts` | `accounts.create`、注册字段、`starter_template`、`reason` 和 `Idempotency-Key` 请求头 | 原子创建玩家账号、初始角色存档和审计，返回 `account` 与 `character`。 |

试玩时，管理员在「账号 → 开通试玩账号」填写昵称、用户名、初始密码，选择可用的初始角色。把游戏服务地址、用户名和初始密码交给玩家。玩家登录后可选择已准备好的角色加入房间。开通重试沿用原请求键时返回原回执。模板和初始数据来自玩法目录，身份模块负责账号规则。[试玩开通验收](../../server/platform/backend/operator_account_provision_postgres_test.go)

## 按 ID 批量读取账号

受信 Go 服务可调用 `Store.LookupAccounts`。运营接口 `POST /v1/admin/accounts/lookup` 要求 `accounts.read`，请求为 `{"account_ids":["id-a","id-b"]}`。每次最多传 64 个 ID，结果 `accounts` 按第一次出现的顺序去重，跳过不存在或进入删除流程的账号。封禁账号仍可查询，空列表返回空数组。

有 `accounts.identity` 的运营账号可以看到用户名及适用的邮箱验证状态。有 `acl.manage` 时可以看到账号的运营权限模板。[双宿主 PostgreSQL 验证](../../server/platform/backend/account_lookup_postgres_test.go)

## 公开资料编辑

当前公开资料字段为 `display_name`。显示名会去掉首尾空白，限 1 至 32 个 Unicode 字符，可以同名。玩法可继续用公开资料存档集合保存自定义字段。

| 请求 | 入参 | 结果 |
| --- | --- | --- |
| `GET /v1/accounts/me` | 当前游戏会话 | 返回账号资料和十进制字符串 `profile_revision`。C# SDK 使用 `AccountAsync`。 |
| `PATCH /v1/accounts/me` | `display_name`、上次读取的 `profile_revision` 作为 `revision` | 返回同一账号的最新资料与修订。C# SDK 使用 `UpdateDisplayNameAsync`。 |
| `GET /v1/admin/accounts/{account}` | `accounts.read` | 账号详情包含 `profile_revision`。用户名和邮箱验证状态按 `accounts.identity` 授权。 |
| `PATCH /v1/admin/accounts/{account}/profile` | `accounts.profile.write`、`display_name`、`revision`、`reason` 及 `Idempotency-Key` 请求头 | 返回 `account_id`、`display_name` 和 `profile_revision`，每个操作写入一条审计。正式玩家、游客和已封禁的玩家均可作为目标。 |

玩家编辑、运营编辑和玩法的 `MultiUpdate` 使用同一个资料修订。显示名变化时修订递增，同名写入保持原修订。旧修订返回 409，重新读取后再确认修改。运营可以用原请求键重试并得到原回执。已有游戏和房间会话可以继续使用。[跨宿主并发及审计回归](../../server/platform/backend/account_profile_postgres_test.go)

## 游客登录和转正

在接收玩家登录的宿主启动 JSON 中设置 `"guest_auth_enabled": true`，默认关闭。`check-config` 和运营台「宿主配置」可查看生效状态。C# SDK 用 `CreateGuestKey()` 生成 32 字节随机凭据，以 43 个字符的不带填充 Base64URL 编码存入客户端凭据存储。服务端保存摘要。客户端以 HTTPS 发送密钥。[启动设置](CONFIGURATION.md#可选游客邮件与-steam-服务)

| 请求 | 输入 | 结果 |
| --- | --- | --- |
| `POST /v1/sessions/guest` | `guest_key`，可选 `display_name` | HTTP 201，返回玩家会话及 `guest: true`。填写昵称时允许首次创号，省略或留空时只尝试恢复。关闭游客入口的宿主返回 `503 guest_auth_unavailable`。 |
| `GET /v1/accounts/me` | 当前玩家访问令牌 | 游客账号带 `guest: true`。 |
| `POST /v1/accounts/guest/upgrade` | 当前玩家访问令牌和 `guest_key`、`username`、`password`，可选 `email` | HTTP 200，返回原账号的正式资料。已有游客会话可在游客登录入口关闭期间转正。 |

SDK 的 `LoginGuestAsync` 可以在另一宿主用原密钥登录。相同密钥并发首次登录时，数据库只会创建一个账号，也不会覆盖首次保存的昵称。有效但未知的密钥在只尝试恢复时返回 401。

`UpgradeGuestAsync` 在一个事务中保存用户名、密码和选填的邮箱，并撤销同账号其他 HTTP 游戏会话。账号 ID、当前访问及刷新令牌和原房间预留仍可使用，角色、存档及资产沿用原归属。已经签发的 UDP 凭据按房间准入和到期规则处理。旧游客凭据退出登录用途后也无法用来创建新账号。当前会话用同一密钥和相同资料重试时获得同一账号。用户名或邮箱被占用时返回 409。转正后可用用户名和密码跨设备访问原账号。

## 邮箱所有权验证

邮箱验证与注册、游客转正和密码登录分别调用。启用同一份 JSON 的 `smtp.enabled` 后，接收玩家请求的宿主可通过 STARTTLS 发验证邮件。普通注册和转正可以在未配置邮件服务的环境使用。验证状态只适用于当前绑定地址。

| 请求 | SDK | 结果 |
| --- | --- | --- |
| `GET /v1/accounts/email-verification` | `EmailVerificationAsync` | `available` 表示本宿主可以发信且账号已绑定邮箱。`verified` 和可选的 `verified_at` 表示当前地址的验证状态。 |
| `POST /v1/accounts/email-verification/requests` | `RequestEmailVerificationAsync` | 接收发送请求后返回 204。邮件由后台发送。宿主未配置邮件服务时返回 `503 email_verification_unavailable`。 |
| `POST /v1/accounts/email-verification` | `ConfirmEmailAsync` | 提交 `{ "code": "邮件中的验证码" }`。成功为 204，无效、过期或账号不匹配时返回 `400 invalid_email_verification_code`。 |

三个接口都要求当前玩家会话。每个地址的发送间隔为一分钟，验证码有效期为 20 分钟，同一账号只接受最新的一条。发件节点和确认节点可以不同。确认成功后，在验证码有效期内可以安全重试并保留首次确认时间。邮箱地址改变时旧验证码和旧确认状态立即失效。验证码和游客凭据都以摘要存储。

Godot 登录后在「玩家面板 → 账号」验证邮箱。运营详情只展示邮箱验证状态。邮箱投递使用测试发送器验证收件人和验证码，真实 SMTP 中继由部署配置提供。[双宿主游客验收](../../server/platform/backend/guest_auth_postgres_test.go) · [跨宿主验证邮件](../../server/platform/backend/email_verification_postgres_test.go) · [Windows C# 联测](../../server/scripts/postgres_scenarios.py)

## 自助导出与删除

导出与删除需要玩家自己的游戏会话，并再次核对当前密码或游客密钥。请求 JSON 只传 `password`、`guest_key` 中与当前账号类型匹配的一项。

| 请求 | C# SDK | 结果 |
| --- | --- | --- |
| `POST /v1/accounts/me/export` | `ExportAccountDataAsync` / `ExportGuestAccountDataAsync` | 下载 `astra-account-v1.json`，其 `format_version` 为 1。 |
| `DELETE /v1/accounts/me` | `DeleteAccountAsync` / `DeleteGuestAccountAsync` | 另外提交本人账号 ID `confirm_account_id` 和 `deletion_key`。HTTP 202 表示已接单，状态为 `pending`。 |
| `GET /v1/account-deletions/current` | `AccountDeletionAsync` | 通过 `Authorization: Bearer <deletion_key>` 查询。返回 `pending` 或 `complete`、请求时间和完成时间。回执键未知或结案已满 30 天时返回 404。 |

导出从一次 PostgreSQL 只读快照读取本人资料、角色与存档、对象、账号云存档槽、资产、成绩、社交关系、自己发出的消息和个人通知。`save_slots` 按槽号排序，每项为 `{"slot": 0, "value": …}`。字段按白名单选取，登录密钥、渠道收据原文、运营备注与别人发来的私聊正文不在归档内。玩法可在同一快照附加 `game_data`，目前有个人探索掉落、自己的农场操作与自有农场的作物状态。快照超过数据预算时返回 `413 account_export_too_large`，没有部分下载。[平台归档格式](../../server/platform/backend/account_export.go) · [玩法归档格式](../../server/game/account_data.go)

提交前用 `CreateAccountDeletionKey()` 生成并保存随机回执键。服务端仅保留摘要。若提交后连接中断，可先用这把键确认是否已接单。需要持续展示进度时，每两秒查询一次。请求提交的同一事务会撤销所有 HTTP 会话、刷新令牌、登录绑定与密码重置凭据。后台宿主接手断开房间连接、撤回房间席位和关闭该账号自有的房间，然后删除活跃数据库中的账号、角色、存档及关联资料。宿主中断后其他节点可以继续处理。[后台接手与回执过期回归](../../server/platform/backend/account_deletion_worker_postgres_test.go)

队伍与公会有其他成员时会移交所有权。其他玩家自己的聊天和已发资产保留，同一次战斗的延迟发奖也仍可为其他玩家完成。保留去重所需的订单记录、摘要、已删除角色的标识和部分运营审计记录。旧备份和历史房间录制按各自的保留流程管理。[数据库回归](../../server/platform/backend/account_delete_store_postgres_test.go) · [Windows 双宿主 GNS 联测](../../client/network/Astra.Network.Tests/AccountDataChecks.cs)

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

`POST /v1/admin/accounts/{account}/game-sessions/revoke` 使用 `accounts.sessions.revoke`，提交 `reason` 和 `Idempotency-Key`。所有旧游戏令牌、相关排队资格和房间准入代次失效。玩家可以重新登录与领票。受信队伍代领的其他成员席位属于账号级授权，由该成员的全会话撤销处理。运营登录使用独立作用域。宿主在主动通知失败时按持久修订分批完成清理。[跨宿主回归](../../server/platform/backend/operator_account_security_postgres_test.go)

## 运营导出与注销

管理员以运营会话处理指定玩家账号。导出使用 `accounts.export`，提交注销和查询回执使用 `accounts.delete`。已封禁的玩家也可以处理。运营人员的账号和自身账号通过运营人员管理流程处理。

| 请求 | 请求内容 | 结果 |
| --- | --- | --- |
| `POST /v1/admin/accounts/{account}/export` | JSON 字段 `reason` | 下载同一格式的 v1 归档。下载响应禁止缓存，记录操作者、目标、原因和版本。 |
| `DELETE /v1/admin/accounts/{account}` | `confirm_account_id` 必须等于路径账号 ID，同时提交 `reason` 和 `Idempotency-Key` 请求头 | 返回 HTTP 202 和当前清理状态。相同操作者、原请求键和参数可跨节点重试，参数变化返回 409。 |
| `GET /v1/admin/accounts/{account}/deletion` | 目标账号 ID | 返回 `pending` 或 `complete`、请求时间和完成时间。结案后可查 30 天。 |

注销提交时撤销玩家会话并从运营账号目录移除该账号。后台使用玩家自助注销的同一清理流程。管理页面可通过「注销进度」按账号 ID 查询，结案后仍可按动作 `delete_player_account` 查看原因和请求键。运营导出在读取快照时和写审计前分别校验原会话与目标，导出内容由同一字段白名单控制。[运营台操作](../admin/README.md) · [真实双宿主验收](../../server/scripts/postgres_operator_accounts.py)

## 导入账号归档

管理员持运营会话和 `accounts.import` 权限可导入当前 v1 JSON 归档，单份文件上限为 40 MiB。在运营台先预览归档，再填写原因和目标资料。预览列出可恢复的角色、存档对象、云存档槽、钱包、物品、玩法数据，以及归档中仅供查阅的章节。

| 请求 | 附加字段 | 结果 |
| --- | --- | --- |
| `POST /v1/admin/accounts/import/preview` | `archive` | 校验格式、注册的角色模板、存档规则、权限和资产数量，返回各章节数量。 |
| `POST /v1/admin/accounts/{account}/import` | `archive`、`reason`、与路径一致的 `confirm_account_id` | 覆盖指定玩家的自有存档集合及匹配角色的可恢复数据。目标仍有房间、席位或进行中的匹配时返回 `409 account_import_active`。 |
| `POST /v1/admin/accounts/import` | `archive`、`reason`、新的 `username` 与 `password`，可选 `email` | 创建可用用户名和密码登录的新玩家。账号、角色和农场使用新的 ID。 |

两个写入接口均使用 `Idempotency-Key`，返回目标账号 ID、归档角色到目标角色的 ID 映射，以及已恢复的存档对象和云存档槽数量。原请求可跨宿主重试。更换归档、原因或新账号凭据后复用原键会返回 409。审计保留操作者、目标、原因、归档摘要和数量。

覆盖时用目标名下的原角色 ID 优先匹配，再按名称和模板匹配。未匹配的归档角色生成新 ID，目标账号仍用原凭据登录。自有存档对象和云存档槽分别按归档完整替换，对应的空数组会清空目标原有数据。保存和索引修订使用目标端的新值。`wallets` 中每项是 `{"character_id":"…","currency":"gold","balance":25}`。导入对匹配角色恢复每种货币及道具的归档余额，清除归档中缺失的币种余额，并为净增减写入新的资产流水。预览的 `wallets` 计数按角色和币种计算。[钱包数据规则](DATA.md#钱包与资产流水)

当前玩法恢复可重映射自有农场作物。目标农场现有访客作物保留，重叠地块触发整笔回滚。历史支付、奖励、交易、榜单、社交、聊天和通知随归档可查阅，归档中的身份与历史记录不参与登录、结算或权益发放。角色、资产、存档、玩法恢复和审计在同一个 PostgreSQL 事务提交。[双宿主验收](../../server/scripts/postgres_operator_accounts.py) · [事务回滚](../../server/platform/backend/operator_account_import_postgres_test.go) · [农场恢复](../../server/game/account_import_postgres_test.go)
