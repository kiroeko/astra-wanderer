# 公会与运营管理

公会、成员和待接受的邀请由 PostgreSQL 跨宿主保存。每个账号可属于一个公会。会长、干部及普通成员使用同一个成员表。

## 玩家入口

| 请求 | 行为 |
| --- | --- |
| `GET /v1/guilds` | 返回公会目录。 |
| `GET /v1/guilds/current` | 返回自己的公会和成员。无公会时返回 `{"guild":null}`。 |
| `POST /v1/guilds` | 玩家提交 `name` 和 `open` 创建公会，成为会长。 |
| `POST /v1/guilds/{id}/join` | 加入开放公会或接受有效邀请。 |
| `POST /v1/guilds/{id}/invites` | 会长或干部用 `account_id` 发送两天有效的邀请。 |
| `PATCH /v1/guilds/{id}/members/{account}` | 会长将其他成员调整为 `officer` 或 `member`。 |
| `DELETE /v1/guilds/{id}/members/{account}` | 会长移除其他成员，或成员自行退出。 |
| `DELETE /v1/guilds/{id}` | 会长解散公会。 |

公会公开资料包括名称、简介、语言、头像地址、加入规则和人数上限，C# SDK 的 `BackendGuild` 提供对应字段。新公会默认上限为 64，加入和接受邀请使用当前上限。公会聊天只允许当前成员读写和订阅。[玩家 API](../../server/platform/backend/guilds.go) · [C# SDK](../../client/network/Astra.Network/BackendClient.LiveOps.cs)

## 运营查询

从运营台的「公会」查目录、详情、成员，或按账号 ID 定位公会。目录支持按名称不区分大小写匹配文字或按公会 ID 精确查找。目录与成员目录均使用键集分页。续页传回 `next_cursor`，并保留原来的搜索条件。快照导出使用管理员权限，包含公会资料和同一数据库快照的完整成员名单。成员记录包括账号 ID、显示名、角色和加入时间。

| 请求 | 权限和结果 |
| --- | --- |
| `GET /v1/admin/guilds?search=&after=&limit=32` | `guilds.read`，返回 `guilds` 和可选 `next_cursor`。 |
| `GET /v1/admin/guilds/{id}` | `guilds.read`，返回资料、`revision`、创建时间与运营用 `metadata`。 |
| `GET /v1/admin/guilds/{id}/members?after=&limit=32` | `guilds.read`，返回同一快照中的 `guild`、`members` 和可选 `next_cursor`。 |
| `GET /v1/admin/accounts/{account}/guild` | `guilds.read`，返回该账号的 `guild` 和 `member`。未加入公会时两值均为 `null`。 |
| `GET /v1/admin/guilds/{id}/export` | `guilds.export`，下载 `format_version: 1` 的公会资料及成员名单。 |

## 运营写入

每次写入提交最新的字符串 `revision` 和操作原因 `reason`，并提供 `Idempotency-Key` 请求头。原因去掉首尾空白后可有 1 至 160 个字符。相同运营账号、请求键和内容重试返回原收据。修改过期修订或复用请求键但改变内容返回 409。遇到修订冲突可以重新读取资料和成员后确认。写入、幂等记录和审计同事务提交。

| 请求 | 权限和行为 |
| --- | --- |
| `PATCH /v1/admin/guilds/{id}` | `guilds.write`，按需提交 `name`、`open`、`description`、`language`、`avatar_url`、`metadata` 或 `max_members`。 |
| `POST /v1/admin/guilds/{id}/members` | `guilds.write`，用 `accounts` 一次加入多个现有账号。返回实际新增数 `added` 和最新 `revision`。 |
| `PATCH /v1/admin/guilds/{id}/members/{account}` | `guilds.write`，用 `role` 设置普通成员或干部。 |
| `DELETE /v1/admin/guilds/{id}/members/{account}` | `guilds.write`，移除指定公会的非会长成员。 |
| `POST /v1/admin/guilds/{id}/owner` | `guilds.write`，用 `account_id` 指定现有成员继任会长，原会长转为干部。 |
| `DELETE /v1/admin/guilds/{id}` | `guilds.delete`，解散公会并清除成员和待接受的邀请。 |

容量可在 1 至 64 之间配置，最低可调到当前成员数。批量加入会核对账号、封禁状态、所属公会和剩余容量。新成员收到持久收件箱通知。同公会已有成员计为原状态，任一目标属于其他公会、被封禁或会导致超额时整批回滚。封禁成员仍可被降级或移除。运营用 `metadata` 接收 JSON 对象，限 4 KiB，仅运营查询和导出返回，审计记录其摘要。

移除成员和解散公会会通知其他宿主刷新公会频道授权。原订阅连接在重新授权时关闭，后续读取和发送按当前成员状态授权。公会解散后，聊天历史仍可在具备权限的运营聊天审核中按原公会 ID 查阅。重新创建同名公会会分配新 ID。

[运营查询](../../server/platform/backend/operator_guild_read.go) · [运营写入](../../server/platform/backend/operator_guild_writes.go) · [双宿主验收](../../server/scripts/postgres_operator_guilds.py)
