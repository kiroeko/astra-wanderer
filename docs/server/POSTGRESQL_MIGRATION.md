# PostgreSQL 与 Redis 切换

本轮切换以 `18393ca` 为回归基线。平台和玩法持久数据、房间目录与席位事务统一使用 PostgreSQL。Redis 为跨宿主实时订阅加速。HTTP、UDP、C# SDK 和 v1 数据契约保持一致。公开发布前使用新建的 v1 开发库。

## 当前已验收

| 范围 | PostgreSQL 验收 |
| --- | --- |
| 连接与 schema | Go 1.26、pgx 和 Goose。平台及游戏 v1 建表，Windows 命令可重复执行迁移并创建运营管理员。真实数据库验证两个连接池争用迁移锁时只执行一次，保留字节序键、唯一约束和完整房间 epoch。 |
| 账号、角色和运营权限 | 账号创建、会话刷新、角色版本和 JSONB、平台身份、密码重置、TOTP、ACL、运营邀请与审计。重复请求、并发更新和跨宿主权限变更通过原有语义验收。 |
| 玩法配置及运行设置 | 按键校验、分页、默认与恢复默认、取消旧排期、待生效发布。两个连接池同时处理排期时只推进一次通知版本。高精度数值在 JSONB 中保留。 |
| 库存、交易和奖励 | 库存更新、交易、运营发放、平台购买、持久奖励和胜场计分通过原有事务及重复请求回归。 |
| 房间目录和世界持久化 | 跨宿主查询、路由、席位竞争、并发建房、过期宿主隔离、大厅 SSE 与世界事务回滚通过 PostgreSQL 回归。 |
| 匹配、队伍和社交 | 匹配门锁、分组确认与过期、队内中继、好友、屏蔽、公会、聊天分页、在线订阅与 Unicode 名称搜索通过 PostgreSQL 回归。 |
| 存档和组合事务 | 批读写删、对象权限及版本冲突、JSONB 索引回填、钱包和存档原子组合一并验证。 |
| 榜单、赛事和玩法持久化 | 排名、尝试次数、赛季切换、赛事报名和回调通过 PostgreSQL 与 SDK 回归。探索掉落用行锁阻塞真实写入并强停宿主，两名玩家重连后各领取一次。 |
| 备份和原生 PostgreSQL | PostgreSQL 17 测试恢复到新库并核对表、索引、触发器和序列。Windows PostgreSQL 19.0 的临时库通过命令建库、账号角色、JSONB 索引和赛事回调的定向测试。 |
| Windows 联合验收 | 真实双宿主、C# SDK、签名 GNS 握手、Godot 社区及林地与农场、断库恢复、掉落日志恢复和备份恢复。 |

## Redis 的职责

PostgreSQL 在事务提交时通知大厅、匹配、收件箱、聊天、在线状态和业务配置的主题变化。每个库选出一个转发宿主，通过 Redis 发布变化的主题。订阅宿主合并短时间内的通知，从 PostgreSQL 读取相关修订和投影，再使用原客户端订阅协议更新。同一在线心跳的普通续期省略通知，在线过期和业务排期继续由宿主检查。PostgreSQL 转发会话断开时其他宿主可以接管。Redis 订阅断线后继续从 PostgreSQL 检查，重订阅后立即核对当前修订，重复通知只读取同一修订。启用方式和轮询周期见 [服务端启动配置](CONFIGURATION.md#redis-跨宿主通知)。

四轮真实双宿主回环测试中，从发起配置发布到经 Redis 送达观察宿主耗时 31–32 毫秒。故障测试切断宿主到 Redis 的 3 条 TCP 连接，断连期间从发起写入到配置、大厅和在线投影均经 PostgreSQL 补上，耗时 312–719 毫秒。测试同时核对健康时大厅、匹配和在线订阅走定向刷新，确认恢复后原有订阅继续、重复提示不产生重复变化，以及 Redis 从启动时就不可达仍可提交并补读。这是本机端到端样本，公网和高负载下应另外采集分位数。[Redis 故障脚本](../../server/scripts/redis_live_recovery.py) · [PostgreSQL 转发验收](../../server/platform/backend/live_publisher_postgres_test.go)

## 本地验证

测试脚本在可用的 Docker 引擎中启动一次性 PostgreSQL 17 和 Redis 8，使用随机凭据和回环端口，结束后清理。Windows 可以使用正在运行的 WSL Docker。

```powershell
python -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --redis
python -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --redis --cluster --certified --backup --drop-journal
```

已有原生 Docker 命令时可省略 `--wsl-distro`。双宿主联测默认使用 `server/out/bridge/Release/astra_native.dll`，也可用 `--native` 指定已有构建。要加入 Godot 场景，用 `--godot` 指定控制台版可执行文件。实际部署从 `server/configs/config.local.json` 读取配置。PostgreSQL 默认端口为 5432，Redis 默认端口为 6379。代码需要 Go 1.26 或更新版本。[配置示例](../../server/configs/config.example.json) · [测试脚本](../../server/scripts/test_postgresql.py)
