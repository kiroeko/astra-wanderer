# 玩家队伍

队伍是关联账号的持久成员组。它可以独立于 UDP 战斗房间存在。任意 API 节点都从 PostgreSQL 读取相同的成员、目录和申请，一名玩家同一时间只能加入一支队伍。

## 加入方式和可见性

| `join_policy` | 玩家自行加入 | 队长邀请 |
| --- | --- | --- |
| `invite` | 需接受邀请 | 可以 |
| `approval` | 提交申请，由队长批准 | 可以 |
| `open` | 有空位时直接加入 | 可以 |

创建时默认 `join_policy: "invite"` 和 `listed: false`。 `listed` 单独控制目录发现。知道队伍 ID 的玩家仍按它的加入方式操作，想让隐藏队伍只接受邀请时可将加入方式设为 `invite`。

队长可以修改可见性、加入方式和标签。切出 `approval` 会清除未决申请。隐藏队伍只从目录移除，原标签仍可在成员的当前队伍结果中读取。队伍支持最多 8 个标签。键最长 24 字符，值最长 48 字符。两者可使用 ASCII 字母、数字、下划线、连字符和点，键使用小写字母。目录按精确值匹配。

## 玩家 API

所有路径都使用玩家 Bearer token。

| 请求 | 响应和约束 |
| --- | --- |
| `POST /v1/parties` | 提交 `capacity`，可选 `join_policy`、`listed`、`labels`。返回创建的队伍。 |
| `GET /v1/parties` | 公开队伍摘要页 `{parties, next?}`，包括人数、容量和队长 ID。 |
| `GET /v1/parties/current` | 返回 `{party}`，包含当前队伍的成员和设置。 |
| `PATCH /v1/parties/{party}` | 队长提交要修改的 `join_policy`、`listed` 或 `labels`。标签整体替换，`{}` 清空。 |
| `POST /v1/parties/{party}/join` | 返回 `{state:"joined", party}` 或 `{state:"pending", request}`。 |
| `GET /v1/parties/{party}/join-requests` | 队长读取尚未过期的申请，包括申请 ID、账号 ID、显示名和时间。 |
| `POST /v1/parties/{party}/join-requests/{request}/accept` | 队长批准，返回 `204`。 |
| `DELETE /v1/parties/{party}/join-requests/{request}` | 队长拒绝，或申请人撤回，返回 `204`。 |

目录默认返回 50 条，`limit` 可设为 1 到 100。将上一页的 `next` 原样传入 `after` 继续读取。可按 `join_policy`、`min_seats` 和多个 `label.<键>` 筛选，所有条件同时满足。玩家与某支队伍的任一成员存在屏蔽关系时，其目录结果会跳过该队伍。C# 客户端的对应方法包括 `ListPartiesAsync`、`JoinPartyAsync`、`PartyJoinRequestsAsync` 和 `ApprovePartyJoinAsync`。

## 申请和匹配

申请在 5 分钟后过期。同一申请者重复申请同一队伍时，会返回原申请。队伍的未决申请数量最多等于配置容量，每个玩家最多同时保留 8 份申请。批准时重新检查有效期、权限、容量、屏蔽关系和玩家的现有队伍。批准、直接加入或接受邀请后，该玩家其他队伍的申请会清除。

新申请会向队长发布 `party_join_request`。批准和拒绝通过玩家通知发布 `party_join_accepted` 或 `party_join_rejected`，通知数据包括 `party_id`、`request_id` 和 `account_id`。

实际加入会在同一个事务里撤销目标队伍和新成员仍处于排队中的匹配票，并触发原有匹配更新通知。处于席位分配阶段的匹配会阻止本次成员变更，已经匹配完成的游戏票据仍然有效。

Godot 队伍页根据所选玩法的容量显示可创建的队伍人数，当前范围是 2 到 8 人。可以在队伍页选择参战角色、按好友名单邀请，或填写队友账号 ID。队长可从同一页把个人世界共享给当前队员，队员选择角色后直接进入该世界。[个人世界队伍入口](PLAYER_WORLDS.md#共享给当前队伍)

## 实时队伍与数据中继

队伍 SSE 是 HTTP 业务通道，按登录与成员身份交付队伍事件和限长临时数据。实时房间的数据通道由原生客户端直接连接 GNS 权威宿主。[联机实现范围](ARCHITECTURE.md#联机实现范围)

`GET /v1/parties/live` 按 Bearer token 的当前游戏会话订阅。服务端从当前成员资格决定可读队伍，客户端无需提交队伍 ID。不同 API 节点使用同一份队伍状态和消息序号。

嵌入平台 API 的 Go 宿主需在启动 HTTP 时运行 `API.RunLive(ctx)`，退出时取消上下文。Astra 启动程序已经启动该循环。循环通过共享 PostgreSQL 检查变更，默认每 750 毫秒检查一次。

| SSE 事件 | 数据 |
| --- | --- |
| `party_snapshot` | `{party}` 为完整当前队伍。首次连接时无队伍则为 `null`。入队后收到新的快照。 |
| `party_roster` | `{party}` 为变更后的完整队伍，包括成员、就绪和设置。短时间内的变更可能合并为最新状态。 |
| `party_leader` | `{party_id, leader_id}` 为现任队长。自动继任和主动移交使用同一事件。 |
| `party_ended` | `{party_id, reason}` 提示清除本地队伍。 `reason` 为 `closed` 或 `membership_ended`。 |
| `party_data` | `{party_id, sequence, sender_account_id, op_code, data}` 为队内中继数据。 |
| `party_data_gap` | `{party_id, after_sequence}` 提示慢连接已错过部分消息。应用依赖此数据维护状态时，应重新读取状态。 |

队员向 `POST /v1/parties/{party}/data` 提交 `op_code` 和 Base64 `data`。操作码为有符号 64 位整数，解码后数据最多 4096 字节，可为空。数据作为原始字节转发给队伍内其他已订阅的游戏会话，同一发送会话不会收到回显。服务端从登录和成员资格确定发送者，并在发送成功时返回 `204`。

每队每秒接受最多 16 条消息，超出返回 `429`。队伍中继暂存最近 64 条消息，超过 10 秒的消息失效。重连或重新加入从新快照开始接收，历史帧无法通过 `Last-Event-ID` 续读。多人持久状态应由相应服务记录。C# 客户端使用 `PartyLiveAsync` 和 `SendPartyDataAsync`。
