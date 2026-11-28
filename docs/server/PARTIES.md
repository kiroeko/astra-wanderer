# 玩家队伍

队伍是关联账号的持久成员组。它可以独立于 UDP 战斗房间存在。任意 API 节点都从 MySQL 读取相同的成员、目录和申请，一名玩家同一时间只能加入一支队伍。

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
