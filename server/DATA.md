# 持久化数据协议 v1

MySQL 表结构由 [版本化 SQL](backend/migrations/) 定义，Go 用 `database/sql` 读取和写入。Goose 记录已执行版本，并在迁移期间持有当前数据库的连接级锁。运行游戏只检查所需版本。发布前可以直接完善 `00001_initial.sql`。第一次公开部署后保留已执行的文件，结构和数据变动通过后续编号迁移应用。

角色行的 `save_data` 是以下形式的 JSON 对象。

```json
{
  "format_version": 1,
  "data": {"level": 1}
}
```

`format_version` 选择解码器。当前解码器读取版本 1 并要求 `data` 为 JSON 对象。具体字段由角色模板和玩法定义。房间加载前，Go 适配器按相应协议将持久角色投影成模拟初值。属性值遵循 [Simulation 属性协议](../simulation/PROTOCOL.md)，实时消息遵循 [Protobuf 网络 v1](../network/PROTOCOL.md)。

MySQL 的 `save_version` 和 HTTP 的 `revision` 是同一个并发修订号。匹配现有修订号的写入成功后加一。新增一个存档格式时，先发布能读旧格式的解码器，再按明确的转换规则迁移。存档修订号、SQL 迁移版本和网络协议版本各自演进。
