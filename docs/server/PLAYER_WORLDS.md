# 个人远征世界与队伍重进

Godot 大厅的「个人世界」可以打开自己的林地世界，也可以进入别人授权的世界。林地地图和默认规则共用。玩家打开的机关、完成的关键遭遇和角色在访客世界的位置各自存档。营地的测绘信标是目前可试玩的持久世界改动。

| 标识 | 含义 |
| --- | --- |
| `map_key` | 地形、默认机关、守卫和出生点的地图内容。 |
| `world_id` | 每账号、每远征模式的一份长期存档。林地与从林地进入的子地图共享这一标识。 |
| `room_id`、`epoch` | 当前模拟房间及其实例代次。宿主更替后使用新房间和新代次。 |

## 访客与持久写入

房主按账号授权访问，也可以随时撤销。授权访客可移动和战斗，可参与完成关键遭遇，并按贡献获得单独的掉落。打开测绘信标需要房主或带 `can_edit` 权限的访客。服务器核验房间权威、世界、角色、权限、生命状态和交互距离。撤销编辑权限只收回世界编辑能力，撤销访问权限还会使席位与恢复资格失效。持久写入在提交时核验权限，宿主也会清理仍留在房间里的撤权席位。

例如 B 在 A 的世界激活信标，结果写入 A 的 `world_id`。B 回到自己的林地时读取自己的信标状态和位置。角色装备和经验仍归角色。房主和已授权访客共用顶层房间容量，林地默认八席，已在子地图保留的席位也计入总数。石室还有自己的两席默认容量。普通进房票和房间目录无法授予个人世界访问权。[启动容量设置](CONFIGURATION.md#房间频率和容量)

世界状态使用 `world_states` 的 v1 JSONB 文档和递增修订号，按地图保存已激活物件和已完成关键遭遇。机关收据与文档同事务提交。同一个角色用同一请求键重试，可以取回原结果。客户端按现有九宫格读取机关的权威状态。角色位置按世界、角色、地图另存，供正常进入林地时读取。[世界驻留和预取](../network/WORLD_RESIDENCY.md) · [存档数据](DATA.md)

## 关键遭遇和个人掉落

远征地图可在 `critical_encounters` 里指定一次性遭遇。`key` 是存档使用的稳定标识。`guard` 从 1 开始对应地图里的守卫顺序。默认林地的遗迹守卫 `ruins-warden` 使用这套规则。发布后应保留已使用的遭遇键，避免把同一个 Boss 的存档识别成新遭遇。

服务端在 PostgreSQL 的同一事务里提交世界完成标记、战斗收据和每个合资格贡献角色的个人掉落，按世界、地图、遭遇键去重。新房读取完成状态后跳过已完成守卫。未领取的关键掉落在同一世界、同一地图继续领取，直到领取或所属数据删除。领取的物品、经验、资产流水和收据同事务提交。普通守卫沿用限时掉落流程，个人世界里的领取范围仍绑定原 `world_id`。[探索存档与掉落](DATA.md#探索地图与掉落)

## 断线与宿主更替

短时掉线先按模式的重连窗口尝试回原席位。宿主终止或连接持续失效时，Godot 尝试安全重进。客户端提交旧房间 ID 和原角色身份，沿用同一个登录会话。后端等旧权威退出后，在健康宿主上重新打开该 `world_id`，给原来具备访问权且保留恢复资格的角色签发各自的新票。多名队员同时请求时汇合到同一新房。进出子地图的席位、过图收据和恢复记录在同一事务更新。若交接已提交但客户端没收到结果，仍可用最近的源房间定位该次联机。显式离开或被房主撤权后，旧房间 ID 无法再用于恢复。

安全重进统一回到林地营地。已提交的世界改动、关键遭遇与奖励继续生效，未完成战斗从新房初值开始，当前血量、冷却、临时 Buff 和飞行物随旧实例结束。每份个人世界同一时间由一个宿主管理。整个房间族可以换宿主，九宫格仍按现有规则控制区块驻留和同步。[原席重连协议](../network/PROTOCOL.md#自动重连原席位) · [房间录制和恢复](REPLAY.md)

## 客户端接口

| 请求 | 用途 |
| --- | --- |
| `GET /v1/personal-worlds` | 列出自己拥有及受邀访问的世界。 |
| `POST /v1/personal-worlds/{mode}/open` | 提交 `character_id`，打开自己的世界并取票。 |
| `POST /v1/personal-worlds/{world}/visit` | 提交 `character_id`，访问已授权世界并取票。 |
| `PUT / DELETE /v1/personal-worlds/{world}/visitors/{account}` | 房主授权或撤销。授权时提交 `can_edit`。 |
| `POST /v1/personal-worlds/{world}/recover` | 提交原 `character_id` 及 `room_id`，取得替换票。等待旧权威退出时返回 `409 world_recovering`，客户端按现有重试间隔等待。 |
| `DELETE /v1/personal-worlds/{world}/presence/{character}` | 本次离开世界，作废恢复资格并释放当前席位。 |
| `POST /v1/rooms/{room}/world-objects/{object}` | 提交 `character_id` 和请求头 `Idempotency-Key`，请求激活采用此协议的物件。 |

## 验收

Windows 可使用以下命令启动临时 PostgreSQL，编译正式宿主和 C# 验收客户端，并通过签名 GNS 跑两个宿主进程。

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --client -- ./game/native -run '^TestPostgresPersonalWorldRallies(EightPlayersAcrossSignedProductionHosts|ConfiguredTwelvePlayers)$' -v
```

同一场景分别使用默认八席和启动 JSON 配置的十二席。客户端在旧宿主激活信标、击倒关键守卫、留下待领掉落，并打伤一个普通守卫。房满时额外授权访客取票会收到 `room_full`。强停旧进程后，全队回到同一世界的新房，看到已激活信标和满血的普通守卫。验收还会检查关键守卫保持已完成、每席奖励各结算一次、主动离开后旧凭据失效，以及访客自己的世界分支保持独立。[强停及持久化断言](../../server/game/native/personal_world_recovery_windows_test.go) · [客户端操作](../../client/network/Astra.Network.Tests/PersonalWorldRecoveryChecks.cs)

将 `ASTRA_TEST_GODOT_EXE` 设为 Godot .NET 控制台程序的完整路径，再用相同命令运行 `TestPostgresGodotAutomaticallyReentersPersonalWorldAfterHostExit`，可验证试玩大厅、信标交互和强停后自动重进。[Godot 试玩验收脚本](../../server/game/native/testdata/godot-personal-recovery.gd)
