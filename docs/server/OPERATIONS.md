# 具名操作与运营调用

游戏模块用 `backend.NewOperation[输入, 输出]` 声明具名操作、输入 JSON Schema、示例和 Go 函数，启动时把定义传给 `APIOptions.Operations`。平台负责玩家认证、严格输入校验、超时和错误响应。正常玩家调用 `POST /v1/rpc/{id}`，正文是该操作的 JSON 对象。C# 可以用 `CallRpcAsync<TRequest, TResponse>` 接入。[注册代码](../../server/platform/backend/operations.go) · [实际玩法注册](../../server/game/operations.go) · [C# SDK](../../client/network/Astra.Network/BackendClient.Operations.cs)

`APIOptions.OperationHooks` 接收 `NewOperationHook[输入, 输出]` 生成的钩子。前置钩子可拒绝请求或调整玩法允许的输入，调整后仍经过端点校验。后置只观察成功结果的副本。处理失败时不调用后置，后置报错、超时或 panic 保留原响应和已提交数据。需要持久效果的代码使用原事务和 outbox。一次幂等重试如果返回成功，可以再次触发观察。

Go 操作及前后置钩子可通过 `backend.OperationTraceID(ctx)` 读取宿主生成的关联 ID。用同一上下文调用 `Rooms.Signal` 时，权威宿主在通过集群认证后沿用该 ID。开启调试日志可用 `trace_id` 对照操作与房间信号。前后置钩子、房间信号期限和回放分别沿用各自的执行规则，模拟只读取信号名与确定性载荷。 [双宿主回归](../../server/platform/backend/room_signal_postgres_test.go)

## 现有 REST 入口

HTTP 入口沿用原路径、状态码和响应结构。运行时登记的 REST 操作复用原有钩子并发上限、超时和错误隔离。没有登记钩子的调用直接走原处理链。REST 操作的类型描述如下，具名 RPC 和运营目录使用各自已登记的 JSON Schema。

| 范围 | 可登记的操作 ID | 可改写的输入 |
| --- | --- | --- |
| 账号资料 | `accounts.create` · `accounts.get` · `accounts.update` · `accounts.delete` | 创建和编辑的显示名。账号归属、旧修订和删除凭据保持原请求值。 |
| 游戏会话 | `sessions.login` · `sessions.refresh` · `sessions.logout` · `sessions.guest` · `accounts.guest_upgrade` | 游客显示名。其余操作可按策略允许或拒绝。 |
| 渠道登录和绑定 | `sessions.platform_login` · `accounts.platform_link` · `accounts.platform_unlink` | 可拒绝操作，使用原提供方和验证结果。 |
| 账号和好友 | `social.accounts.lookup` · `social.accounts.search` · `social.relations.list` · `social.friends.list` · `social.friends.characters` · `social.friends.requests` · `social.friends.suggestions` · `social.friends.request_batch` · `social.friends.remove_batch` · `social.blocks.list` · `social.blocks.add_batch` · `social.friends.request` · `social.friends.accept` · `social.friends.cancel_request` · `social.friends.remove` · `social.friends.metadata` · `social.blocks.add` · `social.blocks.remove` | 批次和查询条件经过原来的身份、可见性与规模限制。单项操作保留路径目标，私有好友属性可以改写。 |
| 聊天和收件箱 | `chat.history` · `chat.send` · `chat.edit` · `chat.remove` · `notifications.list` · `notifications.read` · `notifications.delete` | 历史与收件箱查询、收件人自己的删除批次、聊天正文。频道、消息和聊天发送的幂等键保持原请求值。 |
| 对象与存档槽 | `storage.list` · `storage.read` · `storage.write` · `storage.delete` · `storage.batch_read` · `storage.batch_write` · `storage.batch_delete` · `storage.query` · `save_slots.list` · `save_slots.read` · `save_slots.write` · `save_slots.delete` | 目录分页和索引筛选值、批读条件、单项或批写的值。索引、集合和归属范围固定，修改或删除的对象及其修订保持原请求值。 |
| 榜单与赛期 | `leaderboards.lookup` · `leaderboards.seasons` · `leaderboards.list` · `leaderboards.around` · `scoreboards.lookup` · `scoreboards.directory` · `scoreboards.list` · `scoreboards.around` · `scoreboards.windows` · `tournaments.directory` · `tournaments.ranks` · `tournaments.lookup` · `tournaments.around` · `tournaments.join` | 排名分页、批查和赛程筛选。独立分数榜使用参赛者 ID，模式胜场与赛事使用角色 ID。榜单、赛期窗口、排名锚点或起始名次沿用原请求的范围。 |
| 公会和成员 | `guilds.directory` · `guilds.current` · `guilds.create` · `guilds.update` · `guilds.delete` · `guilds.join` · `guilds.invite` · `guilds.change_member_role` · `guilds.remove_member` · `guilds.ban` · `guilds.unban` · `guilds.bans` | 分页、创建字段、公开资料、分配角色以及封禁时长。公会、成员、目标批次和资料修订保持原请求值。 |
| 公会申请 | `guilds.applications.mine` · `guilds.applications.list` · `guilds.applications.submit` · `guilds.applications.withdraw` · `guilds.applications.review` · `guilds.applications.review_batch` | 分页与审批决定。公会、申请和审核人的范围按原请求校验。 |
| 房间与大厅目录 | `rooms.list` · `rooms.list_page` · `rooms.lookup` · `rooms.get` · `parties.directory` · `matchmaking.queues` | 可见目录的筛选条件、公开列表游标与批查 ID。读取单房间时沿用路径目标。 |
| 渠道购买 | `purchases.redeem` | 可允许或拒绝操作。原购买凭据和角色仍在验证及入账流程中处理，后置仅获商品及奖励。 |
| 角色创建 | `characters.create` | 名称及已登记的角色模板。 |

登录和注册的前置观察在账号身份尚未建立时运行，调用者为空。刷新只对已通过数据库检查的游戏凭据运行前置，原刷新令牌在签发事务内再次校验。运营会话从共用路径刷新时仍走运营规则。登录和刷新后置收到账号 ID、会话 ID 和有效期。密码、游客密钥、渠道票据和访问及刷新令牌都不传入钩子。账号资料后置只读取公开显示名、账号标识和资料修订等字段。

对照 Nakama `e33f5e72` 的 `apigrpc/apigrpc.proto` 及 `server/runtime.go`，已接入账号与启用渠道会话、好友与消息历史、通知、对象存档、公会和成员、公开榜单与赛事名次、匹配统计、房间与队伍目录、购买验证所对应的 Astra 路径。Astra 以一个当前公会及其成员读取承载公会成员数据，封闭公会的入会审核走申请流程。Astra 的存档索引查询、固定存档槽和按赛期分页的接口沿本项目的协议。Nakama 的 `StorageIndexList` 是受信运行时调用。

`GetAccount` 对应 `GET /v1/accounts/me`。前置只能观察已认证游戏会话或拒绝读取，允许访问时使用本请求已经校验的账号快照。后置读取脱敏视图，原响应继续向本人返回其资料。Nakama 的设备凭据登录对应 Astra 的可选游客密钥登录和原账号恢复。邮箱密码注册、登录分别对应已有两个入口，游客挂接邮箱对应转正。多设备绑定和单设备撤销取决于后续账号能力。

玩家 `POST /v1/events` 使用独立的类型化 `BeforePlayer` 与 `AfterPlayer`。事件前置改写会重新验证，后置在接收成功后运行。频道订阅、在线关注、房间席位及队伍实时动作属于 Nakama 的实时封包钩子范围。Astra 的聊天历史、持久消息发送和编辑已有本表登记，频道名单和在线关注仍通过各自的实时接口。 [玩家事件钩子](PLATFORM_EVENTS.md#go-注册与取消) · [实时消息明细](parity/NAKAMA_PLAYER.md#实时消息)

榜单和赛事写分由权威玩法和内部服务承担。玩家计分写删及外部好友导入仍有渠道差异。Steam 订阅查询和取消有独立 REST 入口，渠道付款通过报表同步。邮件确认、密码找回、导出、角色其他操作、赛事系列和参赛次数、队伍维护、座位及票据变更、运行时流和运营流程暂未接入本表。[Steam 订阅](COMMERCE.md#订阅与权益) · [账号、社交、存档和排名回归](../../server/platform/backend/operations_rest_postgres_test.go) · [公会和索引回归](../../server/platform/backend/operations_rest_domains_postgres_test.go) · [身份和游客回归](../../server/platform/backend/operations_rest_identity_postgres_test.go)

## 运营台

「接口操作」从 `/v1/admin/operations` 获取可见目录，同一注册表在 `/v1/admin/operations/openapi.json` 生成 OpenAPI。目录要求 `operations.read`。执行需要同时具备 `operations.invoke` 及操作声明的领域权限。涉及玩家账号还需要 `accounts.read`。

`POST /v1/admin/operations/{id}/invoke` 提交 `reason`、`input`，以及操作要求时的 `target_account_id`。只读调用区分登录的运营账号和被查询的玩家。审计保存操作、目标、原因和结果状态。角色创建当前只显示契约。存档槽目录查询返回槽位和版本等元数据。[双宿主回归](../../server/platform/backend/operations_postgres_test.go)

受信任的 Go 模块可用 `backend.NewOperatorMutation[输入, 输出]` 登记针对一个指定账号的写操作。将定义加入同一个 `APIOptions.Operations`，在 `OperatorPermission` 指定已有的领域 `.write` 权限，例如 `notes.write`。运营专用目录的 `scope` 为 `operator`，`mutating` 为 `true`，调用入口需要运营令牌和额外的 `operations.mutate`。目标账号须存在且未申请注销。提交时固定携带 `target_account_id`、`reason`、`input` 及 `Idempotency-Key`。后台在执行前显示目标账号与操作，提交失败后可用同一键重试。

写回调签名为 `func(context.Context, backend.OperatorMutationTx, backend.OperationCaller, Input) (Output, error)`。回调通过 `OperatorMutationTx` 的 `ExecContext`、`QueryContext` 和 `QueryRowContext` 访问数据库，并返回类型化回执。平台在同一事务提交业务写入、审计和重试回执。校验失败或回调返回错误时回滚。重试复核会话、领域授权和目标状态，同键同输入返回原回执，同键不同操作、目标、原因或输入返回 `409`。审计记录操作、账号、原因和请求键，原始输入留在请求内。回执应只含该账号范围内可向运营人员返回的信息。回调应使用传入的上下文执行受信的业务 SQL，并由平台负责事务边界。外部调用和长任务须走各自的业务流程。 [注册与事务](../../server/platform/backend/operations_mutation.go) · [双宿主回归](../../server/platform/backend/operations_mutation_postgres_test.go)
