# 具名操作与运营调用

游戏模块用 `backend.NewOperation[输入, 输出]` 声明具名操作、输入 JSON Schema、示例和 Go 函数，启动时把定义传给 `APIOptions.Operations`。平台负责玩家认证、严格输入校验、超时和错误响应。正常玩家调用 `POST /v1/rpc/{id}`，正文是该操作的 JSON 对象。C# 可以用 `CallRpcAsync<TRequest, TResponse>` 接入。[注册代码](../../server/platform/backend/operations.go) · [实际玩法注册](../../server/game/operations.go) · [C# SDK](../../client/network/Astra.Network/BackendClient.Operations.cs)

`APIOptions.OperationHooks` 接收 `NewOperationHook[输入, 输出]` 生成的钩子。前置钩子可拒绝请求或调整玩法允许的输入，调整后仍经过端点校验。后置只观察成功结果的副本。处理失败时不调用后置，后置报错、超时或 panic 保留原响应和已提交数据。需要持久效果的代码使用原事务和 outbox。一次幂等重试如果返回成功，可以再次触发观察。

## 现有 REST 入口

HTTP 入口沿用原路径、状态码和响应结构。运行时登记的 REST 操作复用原有钩子并发上限、超时和错误隔离。没有登记钩子的调用直接走原处理链。REST 操作的类型描述如下，具名 RPC 和运营目录使用各自已登记的 JSON Schema。

| 范围 | 可登记的操作 ID | 可改写的输入 |
| --- | --- | --- |
| 账号资料 | `accounts.create` · `accounts.get` · `accounts.update` · `accounts.delete` | 创建和编辑的显示名。账号归属、旧修订和删除凭据保持原请求值。 |
| 游戏会话 | `sessions.login` · `sessions.refresh` · `sessions.logout` · `sessions.guest` · `accounts.guest_upgrade` | 游客显示名。其余操作可按策略允许或拒绝。 |
| 渠道登录和绑定 | `sessions.platform_login` · `accounts.platform_link` · `accounts.platform_unlink` | 可拒绝操作，使用原提供方和验证结果。 |
| 账号和好友 | `social.accounts.lookup` · `social.relations.list` · `social.friends.suggestions` · `social.friends.request_batch` · `social.friends.remove_batch` · `social.blocks.add_batch` · `social.friends.request` · `social.friends.accept` · `social.friends.cancel_request` · `social.friends.remove` · `social.friends.metadata` · `social.blocks.add` · `social.blocks.remove` | 批次和查询条件经过原来的身份、可见性与规模限制。单项操作保留路径目标，私有好友属性可以改写。 |
| 聊天和收件箱 | `chat.history` · `chat.send` · `chat.edit` · `chat.remove` · `notifications.list` · `notifications.delete` | 历史与收件箱查询、收件人自己的删除批次、聊天正文。频道、消息和聊天发送的幂等键保持原请求值。 |
| 对象与存档槽 | `storage.list` · `storage.read` · `storage.write` · `storage.delete` · `storage.batch_read` · `storage.batch_write` · `storage.batch_delete` · `save_slots.list` · `save_slots.read` · `save_slots.write` · `save_slots.delete` | 目录游标和条数、批读条件、单项或批写的值。修改或删除的对象及其修订保持原请求值。 |
| 榜单与赛期 | `leaderboards.lookup` · `leaderboards.seasons` · `leaderboards.list` · `leaderboards.around` · `scoreboards.lookup` · `scoreboards.directory` · `scoreboards.list` · `scoreboards.around` · `scoreboards.windows` · `tournaments.directory` · `tournaments.ranks` · `tournaments.lookup` · `tournaments.around` · `tournaments.join` | 排名分页、批查角色列表和赛程筛选。任何榜单、赛期窗口或角色锚点都沿用该请求原先的范围。 |
| 角色创建 | `characters.create` | 名称及已登记的角色模板。 |

登录和注册的前置观察在账号身份尚未建立时运行，调用者为空。刷新只对已通过数据库检查的游戏凭据运行前置，原刷新令牌在签发事务内再次校验。运营会话从共用路径刷新时仍走运营规则。登录和刷新后置收到账号 ID、会话 ID 和有效期。密码、游客密钥、渠道票据和访问及刷新令牌都不传入钩子。账号资料后置只读取公开显示名、账号标识和资料修订等字段。

公会目录和成员管理、房间与队伍操作、存档索引查询、渠道购买、赛事系列和参赛次数需要逐条接入或单独验收。邮件确认、密码找回、导出和运营认证各自有专门的凭据及权限流程。GNS 动作沿用实时通道，没有经过这些 REST 钩子。[双宿主回归](../../server/platform/backend/operations_rest_postgres_test.go)

## 运营台

「接口操作」从 `/v1/admin/operations` 获取可见目录，同一注册表在 `/v1/admin/operations/openapi.json` 生成 OpenAPI。目录要求 `operations.read`。允许调用的操作需要同时具备 `operations.invoke` 及操作自己的领域读取权限。涉及玩家账号还需要 `accounts.read`。

`POST /v1/admin/operations/{id}/invoke` 提交 `reason`、`input`，以及操作要求时的 `target_account_id`。它调用明确登记为可运营执行的只读操作，并区分登录的运营账号和被查询的玩家。审计保存操作、目标、原因和结果状态。角色创建当前只显示契约。存档槽目录查询返回槽位和版本等元数据。[双宿主回归](../../server/platform/backend/operations_postgres_test.go)
