# 运营房间检查

## 跨宿主房间目录

运营台房间页通过 `GET /v1/admin/rooms` 从共享权威目录分页查询，需要 `rooms.read`。可按 `id`、`node`、`mode`、名称片段 `name`、`visibility`、`min_connected`、`max_connected` 和最多八个 `label.<名称>` 等值条件筛选。`visibility` 可取 `all`、`public`、`unlisted` 或 `child`。返回按房间 ID 排序的 `rooms` 和续页 `next`，使用相同筛选及 `after` 续页。每页默认 32，最多 100。

目录覆盖活跃宿主的公开房、隐藏房和子房。玩家发现投影缺失时，房间仍可在运营目录诊断。租约到期后该房退出目录。列表包含席位计数、可见性和运行摘要。选中房间后，`GET /v1/admin/rooms/{room}` 才访问承载该房间的宿主以读取成员、计时和热点；展开状态仍使用下面的检查入口。运营房间页按需刷新列表和选中详情。[跨宿主及万房回归](../../server/platform/backend/operator_room_directory_postgres_test.go)

## 读取房间概况

运营台通过 `GET /v1/admin/rooms/{room}/inspect` 读取指定房间。使用房间 ID，允许多个房间同名。请求在共享 PostgreSQL 的在线目录解析宿主，远程请求携带原运营凭证，目标宿主重新校验权限。`rooms.read` 允许读取概况。

概况包含 `room`（ID、显示名、玩法、宿主与席位计数）、权威帧的 `tick`、`epoch`、实体计数 `actor_count`、常驻记录数 `record_count` 和空间记录数 `regional_record_count`。`epoch` 用十进制字符串保留完整的 64 位精度。席位数为宿主当前的连接、重连保留和预留数。实体、记录和空间记录的计数来自同一个已提交 tick。各客户端的同步数据量取决于视野和权限，概况使用计数衡量房间规模。概况中的 `state_available` 表示该玩法登记了可展开的视图。读取概况不会调用玩法的投影函数。

## 展开状态

需要同时拥有 `rooms.read` 和 `rooms.inspect`。请求使用 `?state=1&epoch=<概况返回的 epoch>`，返回概况及可选的 `state`。展开时逐次读取新提交的帧。模式未登记投影时只返回概况。概况请求也可附上 `epoch`，用于在轮询时固定目标实例。

- HTTP `409` 与 `stale_room_epoch` 表示房间实例与所选 epoch 不一致。重新打开房间概况后才能选择新实例的状态。
- HTTP `404` 表示房间已离开当前目录或不在宿主。读取期间关房可返回 HTTP `410`。
- `truncated` 是 [JSON Pointer](https://www.rfc-editor.org/rfc/rfc6901) 路径数组。过长或无效的值用 `null` 表示，省略的键或过大的容器以父路径标记。`""` 表示根对象中有省略或路径数组达到上限。字段名内的 `~` 和 `/` 会作标准转义。

展开的 JSON 状态最多 32 KiB，截断路径最多 8 KiB。单个值最多 1,024 字节的字符串、64 个容器元素、6 层嵌套，整棵树最多处理 128 个值。无效路径键、控制字符、非有限数字和二进制值会被省略或代换。若清理后仍超过编码预算，服务端用空对象和根路径标记此次展开。

## 查看动作目录

使用 `?actions=1&epoch=<概况返回的 epoch>` 请求该房间实例的 `action_catalog`，也可同时加上 `state=1`。这两种展开都需要 `rooms.read` 和 `rooms.inspect`。目录来自房间模式与插件实际安装的动作表，按动作编号排序。

`restricted: true` 表示房间按注册表接收二进制动作，空表表示本房没有这类动作。`restricted: false` 表示该房由世界处理未登记的动作。每个条目提供 `kind`，并按登记情况显示 `name`、插件 `plugin` 和 `payload_bytes`。载荷长度列表由服务端动作准入直接执行。玩法仍可进一步验证调用者、轮次、目标或载荷内容。竞技场和探索有各自的注册表，共耕农场使用 HTTP 玩法入口。[动作注册实现](../../server/platform/netcode/room_actions.go) · [真实双宿主检查](../../server/scripts/postgres_action_catalog.py)

## 玩法登记

`netcode.RoomOptions.InspectState` 接收 `RoomInspectionSource`，返回一个由显式字段组成的 JSON 对象。函数在 HTTP 请求的 goroutine 执行，可能并发读取。房间只在读取当前帧时短暂持锁，编码不占用模拟循环。投影出错时当前请求失败，房间可继续运行。[投影入口](../../server/platform/netcode/room_inspection.go)

`PublicRecord(collection, id)` 可按键读取当前帧的公共常驻记录，返回复制的字节。带归属者的记录、空间记录以及通过 `VisibleRecord` 为不同接收者过滤的记录均不进入读取口。投影没有原始实体、玩家会话、角色存档、事件、传输数据和世界对象。玩法负责选择记录内可以公开的字段。对象使用 `map[string]any`，数组使用 `[]any`，叶值可使用 JSON 基本类型，字段名最多 64 个字节，允许英文字母、数字及 `-_.~/`。投影只读，使用现有的房间和受信动作接口实施有权限的运维操作。

当前共耕农场登记 `state.plots`。每个地块只包含 `planted` 及有作物时的 `ready_at`（UTC）。共耕记录里的播种者字段不会出现在运营投影。其他玩法可按需登记自己的投影。[农场字段选择](../../server/game/farm/inspection.go)

参考 Colyseus `8ddb8531` 的按需查询和截断路径。Astra 的展开读取玩法选定的视图，使用房间 epoch 防止旧请求读到另一个实例。[上游房间检查](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/monitor/src-backend/ext/Room.ts)

运行 `go -C server/platform test ./netcode -run TestRoomInspection` 和 `go -C server test ./game/farm -run TestFarmInspection` 检查投影隔离、预算和农场字段。真实 PostgreSQL 的 `TestPostgresRoomInspectionAcrossHosts` 验证两个宿主上的同名房间、权限变更、转发、错误 epoch、关房和租约过期。[PostgreSQL 验收命令](BACKEND.md#postgresql-测试)
