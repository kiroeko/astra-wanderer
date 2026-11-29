# 独立装配与空库验收

`cmd/astra` 装配完整的 Astra 服务。`server/examples/cmd/timetrial` 用自己的程序入口装配账号会话、运营权限与审计、通用分数榜。两个程序共用 `httpapi/sessions.RegisterPassword` 的注册、登录、刷新和退出路由。示例直接启动 HTTP，收到退出信号后停止接收请求并关闭数据库连接。示例使用永久榜，所选功能无需周期任务。[完整版能力及节点角色](ASSEMBLY.md)

## 选择建表组件

程序在初始化时将选定的组件按依赖顺序传给 `schema.Install`。使用已有事务时调用 `schema.InstallTx`，例如同时建表、建立首个运营账号和创建默认榜。组件维护自己的 SQL，安装器在同一事务记录已安装的 v1 定义。重复安装已登记的组件会复用原表。开服只用 `schema.Check` 检查已安装组件。

| 组件 | 持久数据 | 依赖 |
| --- | --- | --- |
| `identity.SchemaV1()` | 账号、会话和运营权限模板 | PostgreSQL |
| `staff.SchemaV1()` | 运营账号的第二因子、密码重置、审计和请求回执 | 账号会话 |
| `scoreboards.SchemaV1()` | 榜定义、参赛者、分数、记分回执和周期结算进度 | 账号会话 |

竞速服在空库创建 13 张表，含组件安装记录。Astra 的完整 v1 安装复用上述建表定义，并安装它所需的其他表。通用分数榜以参赛者为外键，竞速服登记账号 ID，Astra 登记角色 ID。各入口可继续参与同一个 PostgreSQL 事务。[组件安装器](../../server/platform/schema/install.go) · [榜单身份与事务](LEADERBOARDS.md#独立装配)

## 复用验收范围

| 范围 | 已验证的装配 |
| --- | --- |
| 独立安装 | 竞速服从空 PostgreSQL 安装账号会话、运营权限与审计、通用分数榜，并通过真实 HTTP 运行。 |
| 独立挂载 | 配置、存储、收件箱、社交、持久匹配、资产、赛事和支付等使用 Astra 的完整 v1 表结构，进程按需挂载路由和启动任务。 |
| 复用房间引擎 | `duel` 复用席位 HTTP 和同步引擎，使用独立的纯 Go 对战规则、测试席位实现和内存传输。生产 `Rooms`、跨宿主放置和持久匹配的部署回归在完整 Astra 上执行。 |

为另一款游戏提供生产安装时，按它选定的能力补齐建表依赖和端到端部署验收。[各能力的接线与依赖](ASSEMBLY.md)

## 运行竞速示例

准备 Go 和一个空 PostgreSQL 数据库。保存以下内容到 `server/configs/timetrial.local.json`，并填入本机数据库连接和所选运营账号。该文件由 Git 忽略。

```json
{
  "database_dsn": "postgres://app:replace-password@127.0.0.1:5432/time_trial?sslmode=disable",
  "listen": "127.0.0.1:7081",
  "operator": {
    "email": "operator@example.test",
    "display_name": "Sprint Operator",
    "password": "replace-with-a-local-operator-password"
  }
}
```

在仓库根目录初始化并启动。记下 `init` 输出的 `id`，受信记分使用这个榜单实例 ID。示例默认仅监听本机。

```powershell
go -C server/examples run ./cmd/timetrial init -config ../configs/timetrial.local.json
go -C server/examples run ./cmd/timetrial serve -config ../configs/timetrial.local.json
```

在另一终端注册玩家并登录。注册返回的 `id` 同时是该账号在榜单上的参赛者 ID。

```powershell
$api = 'http://127.0.0.1:7081'
$login = @{ email = 'runner@example.test'; password = [Guid]::NewGuid().ToString('N') }
$account = Invoke-RestMethod "$api/v1/accounts" -Method Post -ContentType application/json `
  -Body ($login + @{ display_name = 'Runner' } | ConvertTo-Json)
$session = Invoke-RestMethod "$api/v1/sessions" -Method Post -ContentType application/json `
  -Body ($login | ConvertTo-Json)
```

将 `<榜单实例 ID>` 换成初始化结果。记分命令由能连接该数据库的受信进程执行，提交经过玩法确认的毫秒数。玩家用会话读取 `sprint` 榜，按最好用时升序比较。

```powershell
go -C server/examples run ./cmd/timetrial record -config ../configs/timetrial.local.json `
  -board '<榜单实例 ID>' -account $account.id -request attempt-1 -milliseconds 7850
Invoke-RestMethod "$api/v1/scoreboards/sprint" -Headers @{ Authorization = "Bearer $($session.access_token)" }
```

运营人员通过 `POST /v1/admin/sessions` 取得运营会话。示例支持密码登录，已启用或要求第二因子的账号由该入口拒绝。修正成绩沿用分数榜的所需权限、修订号和幂等键，在修改成绩的事务内提交审计。[榜单运营入口](LEADERBOARDS.md#运营管理)

## 验收

在仓库根目录运行以下命令可以一起验证 Astra、平台与独立示例。完整验收要求已构建的原生库，并检查 `combined`、`matchmaker`、`room` 三个节点子用例和竞速空库用例都报告 `PASS`。脚本为示例另建空库，并通过 `ASTRA_EXAMPLE_TEST_POSTGRES_DSN` 传入连接。日常直接运行 `go test` 时，缺少集成环境的用例仍可跳过。[联合验收脚本](../../server/scripts/test_postgresql.py) · [节点角色回归](../../server/cmd/astra/assembly_roles_postgres_test.go)

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/bridge/Release/astra_native.dll
```

- **空库和真实 HTTP。** 也可将 `ASTRA_EXAMPLE_TEST_POSTGRES_DSN` 指向一个单独的空测试库，再运行 `go -C server/examples test ./cmd/timetrial -count=1`。用例检查实际安装的表、重复初始化、注册登录、受信记分、查询、运营修正和回执重试，并验证删账号后的级联及请求键保留。测试会在该库留存数据。[空库用例](../../server/examples/cmd/timetrial/postgres_test.go)
- **跨域事务。** 完整平台的 PostgreSQL 用例验证成绩和发奖可以共享事务，写入失败会一起回滚。[事务用例](../../server/platform/backend/scoreboard_standalone_postgres_test.go)
- **纯 Go 房间。** 运行 `go -C server/examples test ./duel -count=1`。示例使用完整版共用的席位 HTTP 入口，接入自己的世界工厂、验票策略和内存传输。验收请求身份、冒名拒绝、双人领票入房、攻击、重复输入去重、倒地状态和未挂载的路由。[对战用例](../../server/examples/duel/duel_test.go)
