# 个人远征世界与队伍重进

Godot 的「进入我的世界」按存档继续到自己的主地图或永久副地图。「世界来访」可以向好友申请、管理收到的申请，以及进入其他玩家已授权的世界。林地地图和默认规则共用。玩家打开的机关、完成的关键遭遇和角色在访客世界的位置按世界分别保存。林地西侧的遗迹石门与门后的房主宝箱可在个人世界中游玩。[玩家存档](DATA.md#玩家存档) · [玩法目标与接线范围](GAMEPLAY_DESIGN.md)

| 标识 | 含义 |
| --- | --- |
| `map_key` | 地形、默认机关、守卫和出生点的地图内容。 |
| `world_id` | 同一张地图内容可以用于不同账号的永久世界和变化可保存的临时任务世界。林地与从林地进入的副地图共享这一标识。 |
| `room_id`、`epoch` | 当前模拟房间及其实例代次。原地接管保留两者，安全重进分配新房间和新代次。 |

## 访客与持久写入

来访申请按世界和申请账号保存，重复申请复用一条记录。房主同意后，访客可在五分钟内领取一份当次来访授权。签发时绑定一个角色和登录会话，有效席位内沿用同一授权。结束来访后需要重新申请。编辑权由房主单独授予。

关闭来访在同一事务更新世界开关、作废访客席位和未使用的单次批准，并登记宿主清理通知。关闭期间拒绝新申请、批准及访客重进。重新开放后，先前作废的批准须重新申请。房主仍可游玩，尚待审批的请求保留。

该世界还有访客席位时，房主需要等访客离开才能进入主线。主线参与期间世界暂停来访，登录和换宿主后继续生效。房主可以照常修改保存的来访偏好 `visits_enabled`，任务结束后才按该偏好计算实际准入。房间准入、重连和访客操作都读有效状态 `visits_open`。任务用的临时世界只允许主人进入。[主线与来访的事务规则](GAMEPLAY_DESIGN.md#主线与来访)

房主按账号授权访问，也可以随时撤销。授权访客可移动和战斗，按配置获得自己的掉落或关键奖励。打开测绘信标需要房主或带 `can_edit` 权限的访客。服务器核验房间权威、世界、角色、权限、生命状态和交互距离。撤销编辑权限只收回世界编辑能力，撤销访问权限还会使席位与恢复资格失效。持久写入在提交时核验权限，宿主也会清理仍留在房间里的撤权席位。

例如 B 在 A 的世界激活信标，结果写入 A 的 `world_id`。B 回到自己的林地时读取自己的信标状态和位置。角色装备和经验仍归角色。房主和已授权访客共用顶层房间容量，林地默认八席，已在子地图保留的席位也计入总数。石室还有自己的两席默认容量。普通进房票和房间目录无法授予个人世界访问权。[启动容量设置](CONFIGURATION.md#房间频率和容量)

世界状态使用 `world_states` 的 v1 JSONB 文档和递增修订号，按地图保存已激活物件和已完成关键遭遇。机关收据与文档同事务提交。同一个角色用同一请求键重试，可以取回原结果。客户端按现有九宫格读取机关的权威状态。角色位置按世界、角色、地图另存，供正常进入林地时读取。[世界驻留和预取](../network/WORLD_RESIDENCY.md) · [存档数据](DATA.md)

### 共享给当前队伍

队长可以在 Godot 队伍页共享个人世界并进入。服务端以提交时的当前队伍成员一次授予访问权限，已有编辑权限继续有效。以后接受组队邀请的人需要队长再次共享，或在个人世界页单独授权。退出队伍后，原先明确授予的访问权可继续在个人世界页使用，房主可随时撤销。

队员在队伍页选角色后进入当前队长的世界。领票时仍核验队伍成员、访客权限和世界容量。队长更替后，入口使用新队长的世界及其授权。[两入口八席与权限回归](../../server/platform/backend/personal_world_party_postgres_test.go)

## 关键遭遇和个人掉落

远征地图可在 `critical_encounters` 里指定一次性遭遇。`key` 是存档使用的稳定标识。`guard` 从 1 开始对应地图里的守卫顺序。`reward` 可专门配置物品，省略时取地图的 `drop`。`delivery` 默认是 `inventory`，非重要奖励可以用 `ground`。`drop_audience` 省略时采用地图的分配方式。默认林地的遗迹守卫 `ruins-warden` 使用直接入背包。发布后应保留已使用的遭遇键。

房间在击倒时确定战斗贡献和奖励名单，交给宿主日志后继续战斗。PostgreSQL 按世界、地图和遭遇键去重，提交世界完成标记、战斗收据和个人奖励。直接发放时一并写入库存与资产流水。有效来访内的正常离场保留本次已分配的奖励资格。持久提交前的访问撤销会服从既有的收回规则。关键遭遇的所有贡献者均失去资格时，房间复位该次遭遇。

普通掉落在 `drop_audience` 为 `room` 时分给当时已入房的每席，包括暂时断开但保留角色的席位。配置 `finisher` 时只归最后一击的玩家。每份掉落绑定领取人、世界、地图、房间和 epoch。同一个房间原地接管或玩家回来时可以继续领，限时 20 分钟。替换房使用新实例，以前留在地上的物品随旧实例结束。领取的物品、资产流水和收据同事务提交。[探索存档与掉落](DATA.md#探索地图与掉落)

记录地图变化的个人世界在配置 `ordinary_guard_respawn_seconds` 后，按地图和 `guard_spawn_keys` 保存普通守卫的刷新时间。出生键按守卫位置清单一一对应。修改出生位置时应保留原键。新房先读仍在冷却的出生点，等到期且附近区块需要模拟时才生成守卫。活怪重开后按出生位置和完整血量初始化。林地和石室默认冷却为 120 秒。[地图配置](../../server/game/exploration/layouts.json) · [普通怪刷新设计](GAMEPLAY_DESIGN.md#普通怪刷新)

## 房主宝箱与共享采集

地图的 `collection_nodes` 登记节点键、名称、类型、位置、交互半径和奖励。`chest` 仅世界主人可以开启，同一世界地图上的节点只打开一次。`gather` 允许同房拥有有效席位的玩家采集，`respawn_seconds` 从实际采集时的数据库时间计算。采集者拿到该世代唯一的一份奖励。房主授权编辑共享机关与领取权限分别判断。[地图示例](../../server/game/exploration/layouts.json) · [权限与结算](../../server/game/exploration_collections.go)

探索状态的 `nodes` 返回视野内可交互的房主宝箱和共享采集节点的世代、可用状态与刷新时间。Godot 按 F 可开箱或采集。服务端核对权威位置、存活状态和席位，在同一事务提交节点进度、奖励、流水和收据。调用使用视图里的 `generation`，同角色重试已成功的世代返回原收据。冷却到期后才能领取下一世代。地图重开和换角色沿用节点原来的进度。[领取事务回归](../../server/game/exploration_collections_postgres_test.go)

### 共享机关与上锁宝箱

`world_objects[].opens_door` 可以为某个机关指定一个地面碰撞矩形。房主或有编辑权限的访客按 F 激活机关后，房间解除对应碰撞。附近队友会收到门所在区块的权威状态，可以马上穿过。地图的 `collection_nodes[].requires_mechanism` 可以引用同地图的机关键。探索状态通过 `locked` 表示前置条件，通过 `ready` 表示当前角色可领取。服务器在发奖事务里重新检查该世界的开启状态、领取权限和可达性。

首发的门开启后在该世界永久保持开启。传送门、机关和采集交互都检查角色与目标之间的静态墙体和仍关闭的门。林地示例把机关放在遗迹入口外，把上锁宝箱放在门后。两席签名 GNS 回归覆盖两人穿过已打开的门、房主领箱、访客采集，以及重开世界后保留机关和刷新状态。[林地地形与机关配置](../../server/game/exploration/layouts.json) · [两席回归](../../server/game/native/personal_puzzle_windows_test.go)

## 林地与子地图的战斗交接

林地和石室属于同一远征。正常通过入口和返回门时，目标房沿用角色当前血量、近战冷却和两张地图共有的投射物技能冷却。目标属性降低生命上限时，会把血量截到新的上限。临时战斗 Buff、待执行的攻击、蓄力和在途投射物随源房席位清理，当前房间守卫的伤害贡献也会清除。冷却依据两房的 tick 频率换算，交接时未参与模拟的时间不消耗剩余秒数。单独的小游戏使用各自的入场与离场规则。

源房在同一个 tick 边界复查条件、取出最后一次已完成的角色状态并退席。目标房的票据携带身份与席位，战斗状态由服务器安装到对应的目标预留位。目标票据在持久席位交接完成后交给客户端。同一请求重试使用同一张票，目标已满或源房复查拒绝时原席位继续有效。交接中途失去宿主时沿用已存世界和安全重进规则。[过图取票](BACKEND.md#玩法与可见性)

## 断线与宿主更替

短时掉线先按模式的重连窗口尝试回原席位。集群启用 `gameplay.expedition_recovery` 后，个人世界顶层房在宿主失效时先尝试从已完成 tick 的检查点续跑。新宿主用同一 `world_id`、房间 ID、epoch 和席位恢复权威。Godot 通过账号接口查到新宿主，用原凭据重接，收到当前位置、战斗、机关和投射物的可见基线。进度以最近有效的检查点为准。

检查点不可用时，Godot 可安全重进。客户端提交旧房间 ID 和原角色身份，沿用同一个登录会话。后端等旧权威退出后，在健康宿主上重新打开该 `world_id`，给原来具备访问权且保留恢复资格的角色签发各自的新票。多名队员同时请求时汇合到同一新房。安全重进落到林地营地，已提交的机关、关键遭遇与奖励继续生效，进行中的战斗从新房初值开始。顶层原地接管适用于权威检查点能完整验证的房间，子地图和跨房中断沿用过图收据及安全重进。显式离开或被房主撤权后，旧房间无法用来恢复该席位。[原席重连协议](../network/PROTOCOL.md#自动重连原席位) · [房间录制和恢复](REPLAY.md)

房间运行故障时，客户端收到 `ROOM_FAILED` 并提示玩家正在安全重进。失去宿主租约时会先尝试接回原席。退役房间的未结算有序结果给原日志留 30 秒重试窗口，包括关键战果和普通守卫的刷新登记。到期后，重新开房会在 PostgreSQL 记录已放弃的旧 tick，从已提交的世界存档重进。若原日志之后恢复，归属于这些 tick 的战果也不会再次结算。[退役战果恢复](../../server/platform/backend/personal_world_recovery.go)

## 客户端接口

| 请求 | 用途 |
| --- | --- |
| `GET /v1/personal-worlds` | 列出自己拥有及受邀访问的世界。 |
| `GET /v1/player-save/world-visits` | 查询本账号发出与收到的待处理申请。 |
| `POST /v1/player-save/world-visits/{owner}` | 申请访问目标账号存档当前的主世界。 |
| `PUT /v1/personal-worlds/{world}/visit-requests/{account}` | 房主提交 `allow`，通过时可另外指定 `can_edit`。 |
| `DELETE /v1/personal-worlds/{world}/visit-requests` | 申请人撤回自己的申请。 |
| `PUT /v1/personal-worlds/{world}/visit-policy` | 房主提交 `open` 保存来访偏好。列表返回 `visits_enabled` 和实际准入 `visits_open`。 |
| `POST /v1/personal-worlds/{mode}/open` | 提交 `character_id`，打开自己的世界并取票。 |
| `POST /v1/player-save/continue` | 由服务端按复活、剧情及存档地图标记提供续玩席位。 |
| `POST /v1/personal-worlds/{mode}/party/share` | 队长提交 `party_id`，向当前队员授予自己世界的访问权并返回世界摘要。 |
| `POST /v1/personal-worlds/{mode}/party/visit` | 当前队员提交 `party_id`、`character_id`，在已有访客授权的条件下领取现任队长世界的入房票。 |
| `POST /v1/personal-worlds/{world}/visit` | 提交 `character_id`，访问已授权世界并取票。 |
| `PUT / DELETE /v1/personal-worlds/{world}/visitors/{account}` | 房主授权或撤销。授权时提交 `can_edit`。 |
| `POST /v1/personal-worlds/{world}/recover` | 提交原 `character_id` 及 `room_id`，取得替换票。等待旧权威退出时返回 `409 world_recovering`，客户端按现有重试间隔等待。 |
| `DELETE /v1/personal-worlds/{world}/presence/{character}` | 本次离开世界，作废恢复资格并释放当前席位。 |
| `POST /v1/rooms/{room}/world-objects/{object}` | 提交 `character_id` 和请求头 `Idempotency-Key`，请求激活采用此协议的物件。 |
| `POST /v1/rooms/{room}/collections/{node}/claim` | 提交 `character_id` 和视图给出的 `generation`。世界宝箱归房主，采集奖励归当前世代实际采集者。 |

## 验收

Windows 可使用以下命令启动临时 PostgreSQL，编译正式宿主和 C# 验收客户端，并通过签名 GNS 跑两个宿主进程。

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --client -- ./game/native -run '^TestPostgresPersonalWorldRallies(EightPlayersAcrossSignedProductionHosts|ConfiguredTwelvePlayers)$' -v
```

同一场景可使用默认八席或启动 JSON 配置的十二席。客户端在旧宿主激活信标、击倒关键守卫，收到直接入背包的每席奖励，再打伤一个普通守卫。房满时额外授权访客取票会收到 `room_full`。强停旧进程后，全队回到同一世界的新房，看到已激活信标和满血的普通守卫。验收还会检查关键守卫保持已完成、每席奖励各结算一次、主动离开后旧凭据失效，以及访客自己的世界分支保持独立。[强停及持久化断言](../../server/game/native/personal_world_recovery_windows_test.go) · [客户端操作](../../client/network/Astra.Network.Tests/PersonalWorldRecoveryChecks.cs)

开启顶层续跑的独立用例保留八名玩家的 SDK 席位和原重连凭据。强停源宿主后，八席接入新的签名 GNS 地址。原房间 ID、epoch、角色 ID、离开营地后的玩家位置、已激活信标和未击倒守卫的剩余血量均被核对。队员在新宿主继续战斗，完成普通守卫结算，并检查旧奖励幂等。

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --client -- ./game/native '-run=^TestPostgresPersonalExpeditionResumesEightOriginalSeatsAcrossSignedHosts$' -v
```

将 `ASTRA_TEST_GODOT_EXE` 设为 Godot .NET 控制台程序的完整路径，再用相同命令运行 `TestPostgresGodotAutomaticallyResumesOriginalExpeditionAfterHostExit` 或 `TestPostgresGodotAutomaticallyReentersPersonalWorldAfterHostExit`，分别验证强停后自动接回原席位和自动安全重进。两个用例都通过试玩大厅进入并操作信标。安全重进用例先在队伍页创建八席队伍，再通过共享按钮进入房主世界。[Godot 试玩验收脚本](../../server/game/native/testdata/godot-personal-recovery.gd)
