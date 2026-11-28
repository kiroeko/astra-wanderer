# PostgreSQL 与 Redis 切换

迁移在 `migration/postgresql` 分支进行，回归基线为 `18393ca`。先让现有服务能力通过真实 PostgreSQL 回归，再接 Redis 跨宿主通知。迁移期间优先保持现有 HTTP、UDP、C# SDK 和 v1 数据契约。公开发布前使用新的 v1 开发库。这一分支需要通过下列验收才可取代 `main` 的 MySQL 运行路径。

## 当前已验收

| 范围 | PostgreSQL 验收 |
| --- | --- |
| 连接与 schema | Go 1.25、pgx 和 Goose。平台及游戏 v1 建表，Windows 命令可重复执行迁移并创建运营管理员。真实数据库验证两个连接池争用迁移锁时只执行一次，保留字节序键、唯一约束和完整房间 epoch。 |
| 账号、角色和运营权限 | 账号创建、会话刷新、角色版本和 JSONB、平台身份、密码重置、TOTP、ACL、运营邀请与审计。重复请求、并发更新和跨宿主权限变更通过原有语义验收。 |
| 玩法配置及运行设置 | 按键校验、分页、默认与恢复默认、取消旧排期、待生效发布。两个连接池同时处理排期时只推进一次通知版本。高精度数值在 JSONB 中保留。 |
| 库存、交易和奖励 | 库存更新、交易、运营发放、平台购买、持久奖励和胜场计分通过原有事务及重复请求回归。 |
| 房间目录和世界持久化 | 跨宿主查询、路由、席位竞争、并发建房、过期宿主隔离、大厅 SSE 与世界事务回滚通过 PostgreSQL 回归。 |
| 匹配、队伍和社交 | 匹配门锁、分组确认与过期、队内中继、好友、屏蔽、公会、聊天分页、在线订阅与 Unicode 名称搜索通过 PostgreSQL 回归。 |
| 存档和组合事务 | 批读写删、对象权限及版本冲突、JSONB 索引回填、钱包和存档原子组合一并验证。 |
| 榜单、赛事和玩法持久化 | 排名、尝试次数、赛季切换、赛事报名和回调通过 PostgreSQL 与 SDK 回归。探索掉落用行锁阻塞真实写入并强停宿主，两名玩家重连后各领取一次。 |
| 备份和原生 PostgreSQL | PostgreSQL 17 测试恢复到新库并核对表、索引、触发器和序列。Windows PostgreSQL 19.0 的临时库通过命令建库、账号角色、JSONB 索引和赛事回调的定向测试。 |
| Windows 联合验收 | 同一轮 PostgreSQL 17 测试通过真实双宿主、C# SDK、签名 GNS 握手、Godot 社区及林地与农场、断库恢复、掉落日志恢复和备份恢复。 |

## 合入前仍需验收

- Redis 先接大厅、匹配、在线状态和配置变更的跨宿主唤醒。PostgreSQL 保存持久版本。验收 Redis 中断期间提交、重新订阅、通知重复和并发写入，并比较通知延迟和数据库轮询负载。
- Redis 接入后再跑完整 Windows 联测，确认两宿主正常启动、停机和恢复，再合入主线。

## 本地验证

测试脚本在可用的 Docker 引擎中启动一次性 PostgreSQL 17，使用随机凭据和回环端口，测试结束后停止并删除该容器。Windows 可以使用正在运行的 WSL Docker。验证命令只使用测试库。

```powershell
python -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 -- ./cmd/astra ./game github.com/kiroeko/astra-wanderer/server/platform/backend -run '^TestPostgres'
```

已有原生 Docker 命令时可省略 `--wsl-distro`。实际配置仍从 `server/configs/config.local.json` 读取，PostgreSQL 默认端口为 5432。已配置的远程数据库默认校验服务器证书，可用 `ASTRA_POSTGRES_DSN` 显式指定连接。代码需要 Go 1.25 或更新版本。[配置示例](../../server/configs/config.example.json) · [测试脚本](../../server/scripts/test_postgresql.py)
