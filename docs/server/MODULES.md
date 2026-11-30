# 独立装配与空库验收

`cmd/astra` 装配完整的 Astra 服务。`server/examples/cmd/timetrial` 用自己的程序入口装配账号会话、运营权限与审计、通用分数榜。两个程序共用 `httpapi/sessions.RegisterPassword` 的注册、登录、刷新和退出路由。示例直接启动 HTTP，收到退出信号后停止接收请求并关闭数据库连接。示例使用永久榜，所选功能无需周期任务。[完整版能力及节点角色](ASSEMBLY.md)

## 选择建表组件

程序在初始化时将选定的组件按依赖顺序传给 `schema.Install`。使用已有事务时调用 `schema.InstallTx`，例如同时建表、建立首个运营账号和创建默认榜。安装器在执行组件 SQL 前验证整组选项的硬依赖。组件的表、索引、约束和安装记录在同一事务提交，重复安装会复用已登记的 v1 组件。启动时用 `schema.Check` 只读校验所需组件。运行跨模块清理的进程使用 `schema.CheckSelection` 核对整份安装名单。

| 组件 | 持久数据 | 依赖 |
| --- | --- | --- |
| `identity.SchemaV1()` | 账号、会话和运营权限模板 | PostgreSQL |
| `deletion.SchemaV1()` | 删号队列、处理期限和完成回执 | 账号会话 |
| `staff.SchemaV1()` | 运营账号的第二因子、密码重置、审计和请求回执 | 账号会话 |
| `scoreboards.SchemaV1()` | 榜定义、参赛者、分数、记分回执和周期结算进度 | 账号会话 |
| `storage.SchemaV1()` | 玩家对象、集合索引定义和索引投影 | 账号会话 |

竞速服在空库创建 13 张表，含组件安装记录。Astra 完整版选择 45 个平台组件，113 张平台业务表各有一份定义。各模块在自己的包里提供 `SchemaV1()` 或具名的扩展组件。完整安装调用这些相同定义，游戏专用表由玩法迁移安装。[组件安装器](../../server/platform/schema/install.go) · [Astra 组件选择](../../server/platform/backend/schema_components.go)

硬依赖包括外键、共享数据库对象和用例执行时必需的表。事务内的组合效果由程序按需接线。公会邀请时可以接好友屏蔽、收件箱通知和聊天成员失效。通用榜单通过参赛者关联账号，Astra 额外安装角色绑定触发器。房间目录依赖结算结果的边界记录，资产发放和赛事派奖分别追加自己的组件。[公会组合效果](../../server/platform/services/community/guilds/repository.go) · [角色榜绑定](../../server/platform/services/competition/scoreboards/character_participants_schema.go) · [房间结果边界](../../server/platform/services/rooms/results/)

## 复用验收范围

| 独立装配 | 空库验收 |
| --- | --- |
| 账号、运营审计与竞速榜 | 真 HTTP 注册、登录、记分、运营修正、审计与级联。 |
| 账号与玩家通用存储 | 对象读写、索引回填、失效会话、删号和过期回执清理。 |
| 配置发布 | 运营权限、幂等发布、定时生效和玩家读回。 |
| 持久收件箱 | 批量投递、标记已读、删号。加装公告后由后台批次投递。 |
| 聊天与好友 | 世界聊天及私聊、幂等发布、在线投递、到期清理和删号。会话鉴权及屏蔽规则有效。 |
| 公会 | 创建、邀请、加入，删号后转移会长。 |
| 房间与匹配 | 生产 `Rooms` 用测试传输和可替换世界创建房间，验证租约、持久席位定位和删号清退。匹配票在另一空库验证提交、读取、撤销和删号。 |
| 资产与交易 | 并发重试同一发放、混合消耗、交易结算、待注销账号的报价和成交拒绝、幂等运营发放和删号。 |
| 赛事 | 发布、报名、运营取消和删号后的名额回收。 |
| 渠道支付 | 验单、去重、退款任务和资产撤回。加装订阅与结算报表后验证权益更新，以及删号保留支付去重证据。 |

`duelhost` 在独立空库显式安装账号、角色、实时修订、房间目录、席位和匹配及其建表依赖。它使用生产 `Rooms` 和 `Matchmaker`，并单独挂载账号、开关房、入离房、重连定位和匹配 HTTP。世界工厂接纯 Go 对战规则，传输使用 GNS。同一组规则也用于内存传输的快速测试。[独立对战入口](../../server/examples/cmd/duelhost/main.go) · [生产房间接线](../../server/examples/duel/host.go) · [各能力的接线与任务](ASSEMBLY.md)

## 按装配清理账号

对外开放删号的程序使用 `schema.CheckSelection` 检查数据库组件名单，挂载 `sessions.RegisterDeletion` 并启动共用的删号和回执清理任务。账号模块在接受请求时清空登录凭据、撤销会话并写入持久回执。清理任务回收依赖数据与会话，在同一事务删除账号并完成回执。通用存储通过外键清除账号拥有的对象和索引值。

Astra 装配额外的渠道解绑、实时房间清退与领域清理。跨宿主清退先于清理事务，匹配和赛事锁先于账号与角色锁。同一库的节点使用相同的删号装配。部署增加数据库组件时，先停止使用旧装配的清理任务，再启用覆盖新组件的任务。[删号服务](../../server/platform/services/identity/deletion/) · [完整平台清理用例](../../server/platform/application/accountretirement/retirement.go)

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

## 运行独立对战服

将以下内容保存到 `server/configs/duel.local.json`。填入空 PostgreSQL 库的连接串，以及本机 GNS 库的绝对路径或相对于 `server/examples` 的路径。[原生库构建](README.md)

```json
{
  "database_dsn": "postgres://app:replace-password@127.0.0.1:5432/duel?sslmode=disable",
  "native_library": "../out/bridge/transport/Release/astra_gns.dll",
  "http": "127.0.0.1:7082",
  "udp": "127.0.0.1:7002"
}
```

在仓库根目录初始化并启动。示例会打印实际 HTTP 和 UDP 地址。测试使用随机回环端口以及一个 `combined` 宿主。[选装清单](../../server/examples/duel/schema.go)

```powershell
go -C server/examples run ./cmd/duelhost migrate -config ../configs/duel.local.json
go -C server/examples run ./cmd/duelhost serve -config ../configs/duel.local.json
```

玩家注册登录后创建 `duelist` 角色，可直接开房或提交双人匹配。服务端返回正式入房票和 UDP 地址。回归用真实 GNS 客户端验证两名玩家进入同一权威房、成功攻击、通过原席续接、关房后清理席位、停机后释放宿主租约。单宿主流程使用独立示例验收，跨宿主路由和故障恢复由 Astra 集群场景验收。[独立实测](../../server/examples/duel/host_postgres_test.go) · [集群场景](../../server/scripts/postgres_scenarios.py)

## 验收

在同一个候选提交的仓库根目录运行以下命令。脚本为完整 `astra migrate` 和各组独立装配分别创建空库。正式验收要求各指定用例实际报告 `PASS`，包括依赖边界、三种节点启停、各组选装、事务失败回滚，以及真实 GNS 对战。日常 Go 测试允许缺少集成环境的用例跳过。[联合验收脚本](../../server/scripts/test_postgresql.py) · [完整空库回归](../../server/cmd/astra/schema_postgres_test.go)

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/bridge/Release/astra_native.dll
```

- **空库和真实 HTTP。** 也可将 `ASTRA_EXAMPLE_TEST_POSTGRES_DSN` 指向一个单独的空测试库，再运行 `go -C server/examples test ./cmd/timetrial -count=1`。用例检查实际安装的表、重复初始化、注册登录、受信记分、查询、运营修正和回执重试，并验证删账号后的级联及请求键保留。测试会在该库留存数据。[空库用例](../../server/examples/cmd/timetrial/postgres_test.go)
- **通用存储与删号。** 空库用例检查缺依赖时整批回滚、重复安装、真实 HTTP 写入、索引回填、撤销会话、后台删号和回执到期。它验证其他玩家的对象与索引仍可正常查询。[存储空库用例](../../server/examples/assembly/storage_postgres_test.go)
- **跨域事务。** 正式验收要求农场收获和榜单发奖的回滚、同键重试及不同请求内容的冲突用例实际通过。角色榜单发奖在包含角色、资产与榜单的完整 schema 上运行，独立竞速服在账号榜的最小 schema 上运行。[农场用例](../../server/game/action_receipts_postgres_test.go) · [榜单发奖用例](../../server/platform/backend/scoreboard_standalone_postgres_test.go)
- **支付、删号与延迟结算。** 正式用例核对同订单并发只发货一次、同键证据变化被拒绝、先到退款阻止发货，以及账本与审计失败时的回滚。另验收删号与匹配分配互斥，及退役房间结算遇到删号时能安全重试。[支付并发与回滚](../../server/platform/backend/platforms_test.go) · [先到退款](../../server/platform/backend/platform_refund_requests_postgres_test.go) · [冲正与审计](../../server/platform/backend/platform_refunds_postgres_test.go) · [延迟结算](../../server/game/expedition_retirement_postgres_test.go)
- **纯 Go 房间。** 完整脚本要求独立对战服的空库、真实 GNS、启动登记失败和停机排空子用例实际通过。排空期间验证分房已关闭、租约继续续期，关房后核对目录和席位已释放。普通 `go test` 也运行同一玩法的内存传输用例，核对重复动作去重和倒地状态。[生产对战回归](../../server/examples/duel/host_postgres_test.go) · [内存传输回归](../../server/examples/duel/duel_test.go)

### 候选验收记录

2026 年 11 月 30 日验收代码提交 `b2794a0b50fb1b47a69f8f49fb3700e176473602`。环境为 Windows x64、Go 1.27.4 和 WSL Ubuntu 24.04 中的 PostgreSQL 17 临时容器。以下命令都从同一候选提交的仓库根目录运行，退出码均为 0。

```powershell
$env:GOWORK = 'off'
go -C server test -count=1 ./...
go -C server/platform test -count=1 ./...
go -C server/examples test -count=1 ./...
```

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/bridge/Release/astra_native.dll
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/bridge/transport/Release/astra_gns.dll -- ./game -run '^TestGameplayBuildDoesNotImportBackend$'
```

- 三个 Go 模块的常规测试通过。联合验收的 35 项指定检查全部报告 `PASS`，包括 Astra 的 `combined`、`matchmaker`、`room` 启停，真实 PostgreSQL 空库安装、支付事务、农场和榜单发奖、删号与延迟结算并发，以及真实 GNS 对战。
- 独立对战服换用仅含 GNS 的原生库再次通过空库、开房、双人匹配入房、战斗、原席重连和关房。登记失败时目录无宿主记录。排空时新的开房请求被拒绝，数据库观察到续租，结束后房间、席位和宿主记录都已释放。
- 独立对战服支持范围限于本机单宿主回环直连。Astra 验收覆盖三种节点的各自启停。支付验收使用测试商户适配器和真实 PostgreSQL。

#### 资产授权与支付履约复验

2026 年 11 月 30 日在代码提交 `9aaddb79873d54d69a141e4c7798a43f072e2d90` 运行了上述三条常规 Go 测试命令和使用 `astra_native.dll` 的完整联合验收，退出码均为 0。正式门槛的 37 项指定检查全部报告 `PASS`，包括新加入的待注销交易和已撤销会话的房内资产写入回归。支付并发去重、账本错误回滚和远征延迟结算也通过。[交易回归](../../server/platform/backend/assembly_trade_postgres_test.go) · [房间授权回归](../../server/platform/backend/world_mutation_postgres_test.go) · [支付回归](../../server/platform/backend/platforms_test.go)
