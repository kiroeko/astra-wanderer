# 持久化数据协议 v1

MySQL 表结构由 [版本化 SQL](backend/migrations/) 定义，Go 用 `database/sql` 读取和写入。Goose 记录已执行版本，并在迁移期间持有当前数据库的连接级锁。运行游戏只检查所需版本。发布前可以直接完善 `00001_initial.sql`。第一次公开部署后保留已执行的文件，结构和数据变动通过后续编号迁移应用。

角色行的 `save_data` 是以下形式的 JSON 对象。

```json
{
  "format_version": 1,
  "data": {
    "level": 1,
    "attributes": {
      "max_health": 200,
      "move_units_per_tick": 80,
      "attack_damage": 10,
      "attack_range": 1000
    },
    "positions": {"arena": {"x": 480, "z": 0}}
  }
}
```

`format_version` 选择解码器。当前解码器读取版本 1 并要求 `data` 为 JSON 对象。具体字段由角色模板和玩法定义。房间加载前，Go 适配器按相应协议将持久角色投影成模拟初值。属性值遵循 [Simulation 属性协议](../simulation/PROTOCOL.md)，实时消息遵循 [Protobuf 网络 v1](../network/PROTOCOL.md)。

演武场从相应地图键读取整数位置，并把存档中的整型基础属性传给 C++。缺省基础属性使用玩法模板默认值。角色没有该地图的位置时使用该席位的起点。血量当前值、Buff、前摇和冷却属于当前演练，新入场和演练重置都按基础属性重新初始化。演练重置使用地图起点。

运行中的席位保存最后完成的权威 tick 投影。Go 每十秒尝试保存变更，并在主动离房、重连窗口到期、关闭房间和有序停服时保存最终位置。保存成功后释放角色占用。多节点写入同时校验席位、宿主租约和实例标识。玩法只合并自己负责的地图位置，角色属性及其他地图数据保留。宿主突然退出时可以恢复最近一次成功保存的位置。

MySQL 的 `save_version` 和 HTTP 的 `revision` 是同一个并发修订号。匹配现有修订号的写入成功后加一。新增一个存档格式时，先发布能读旧格式的解码器，再按明确的转换规则迁移。存档修订号、SQL 迁移版本和网络协议版本各自演进。

`reward_outbox.payload` 同样包含 `format_version: 1` 和 `data`。以下是一个完整的奖励任务。

```json
{
  "format_version": 1,
  "data": {
    "Room": "arena-room-id",
    "Epoch": 42,
    "Tick": 180,
    "Mode": "arena",
    "Characters": ["character-id"],
    "Gold": 25,
    "Item": {"key": "arena-medal", "quantity": 1},
    "OccurredAt": "2026-11-28T00:00:00Z"
  }
}
```

`Epoch` 和 `Tick` 使用无符号 64 位整数。转换工具需要保持其整数精度。`OccurredAt` 用 UTC 的 RFC 3339 时间，精度为微秒。结果 ID 固定为 `room/epoch/tick`，其中 epoch 为 16 位十六进制。进入 MySQL 的奖励任务可以跨进程重试，由原结果 ID 和内容摘要校验收据。事务提交后的收据代表发奖成功。

匹配票据的 `payload.format_version` 也是 1。它记录发起人、请求条件、队员的账号和角色 ID、等级区间及已发放的 UDP 票据。排队记录的有效期为三分钟，已匹配记录随最早到期的入房票据过期。`batch_id` 在申请创建房间和预留席位前提交，其他节点重试时使用同一批次与建房幂等键。

## 开服后的变更顺序

1. 追加一份编号 SQL 迁移，例如 `00002_add_character_region.sql`，并将目标表结构版本随对应 Go 版本提交。MySQL DDL 逐条提交，迁移应能安全重试。先用同版本 MySQL 验证从备份恢复和迁移。
2. 如需改变存档语义，发布可同时读取旧格式和新格式的解码器，继续使用旧格式写入，直到所有写入进程都已认识新格式。
3. 开启新格式写入。对历史数据分批转换，按 `format_version` 和读取时的 `save_version` 更新，发生并发冲突时重新读取再转换。保留转换失败的角色标识和失败原因。
4. 老格式的数据清点完毕后，再移除兼容读写路径或清理旧字段。Protobuf v1 的字段号照常保留。

当前处于发布前，开发库以仓库里的完整 v1 SQL 为基准。如果已有开发库使用早期的 v1 文件初始化，可在新建的开发库执行 `migrate`，旧库可用于导出需要保留的测试数据。
