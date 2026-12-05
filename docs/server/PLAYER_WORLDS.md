# 个人远征世界与队伍重进

续玩接口按存档打开自己的主地图或永久副地图。入场后可发起跨世界来访，服务端按目标世界的设置处理审批和入场。玩家打开的机关、完成的关键遭遇和角色在访客世界的位置按世界分别保存。林地西侧的遗迹石门与门后的房主宝箱可在个人世界中游玩。[玩家存档](DATA.md#玩家存档) · [玩法目标与接线范围](GAMEPLAY_DESIGN.md)

| 标识 | 含义 |
| --- | --- |
| `map_key` | 地形、默认机关、守卫和出生点的地图内容。 |
| `world_id` | 同一张地图内容可以用于不同账号的永久世界和变化可保存的临时任务世界。林地与从林地进入的副地图共享这一标识。 |
| `room_id`、`epoch` | 当前模拟房间及其实例代次。原地接管保留两者，安全重进分配新房间和新代次。 |

## 访客与持久写入

开放地图有四档来访设置，玩家等级 5 解锁。默认允许好友申请（`friends_request`），房主还可选择所有人可申请（`anyone_request`）、好友可直接加入（`friends_open`）或禁止来访（`closed`）。同一永久世界的开放地图共用这个偏好。每位房主同时处理一条申请，审批期限为 20 秒，重复申请沿用原截止时间。获批时开始持久过图，原会话收到 `world_visit_ready` 后查询入场票。好友直入核对当前好友关系，两条路径都使用房主最近的有效安全点。

修改档位时，未使用的申请和批准按新权限处理，已经入场的访客继续本次来访并保留原席重连资格。解除好友时会作废依赖这段关系的申请、批准和席位。普通访客在有效席位内按地图规则参与交互与战斗，宝箱和世界编辑继续校验房主权限。

开放地图的新来访以房间宿主发布的在线席位为准。好友直入和审批都会检查这个状态，签发票据前再次核对。房主短线期间仍持有原席时，既有访客可继续游玩。房主退出登录或原席逾期后，宿主结束访客席位并提供离场原因。访客续玩时使用第一次出发的地图和坐标，落点无法使用时重新选择安全位置。[世界来访规则](../requirements/WORLD_VISITS.md) · [在线判定验收](REQUIREMENTS_GAPS.md#01-房主停在大厅时仍能接待新访客)

该世界还有访客席位时，房主需要等访客离开才能进入主线。主线参与期间世界暂停来访，登录和换宿主后继续生效。房主可以照常修改保存的 `visit_policy`，任务结束后按该偏好恢复 `visits_open`。任务用的临时世界只允许主人进入。[主线与来访的事务规则](GAMEPLAY_DESIGN.md#主线与来访)

授权访客可移动和战斗，按配置获得自己的掉落或关键奖励。开放地图里的测绘信标由房主操作。服务器核验房间权威、世界、角色、权限、生命状态和交互距离。持久写入在提交时核验权限，宿主也会清理仍留在房间里的撤权席位。

例如 A 激活自己的信标，访客 B 在 A 的世界看到这个变化。B 回到自己的林地时读取自己的信标状态和位置。角色装备和经验仍归角色。房主和已授权访客共用顶层房间容量，林地默认八席，已在子地图保留的席位也计入总数。石室还有自己的两席默认容量。普通进房票和房间目录无法授予个人世界访问权。[启动容量设置](CONFIGURATION.md#房间频率和容量)

世界状态使用 `world_states` 的 v1 JSONB 文档和递增修订号。机关状态按世界、地图和机关键独立写入 `expedition_object_states`，激活时间、世界修订、操作回执和奖励在同一事务确认。重试原请求可取回原回执。房间读取自己地图在该修订的机关状态，通过位图恢复门和机关，再按网络视野发布附近的变化。角色位置按世界、角色和地图另存，供继续游玩读取。[机关存档与投影](../../server/game/exploration/mechanism_store.go) · [世界驻留和预取](../network/WORLD_RESIDENCY.md)

战斗组队和开放地图来访各自授权。Astra 玩家按房主的来访设置直接加入好友世界，或使用该世界当次批准的申请。

## 家园准入

启用 `home: true` 的地图时，房主首次进入会创建独立的持久世界。`player_home_worlds` 标记家园，地图进度仍由 `world_states` 管理。默认林地家园键为 `forest-home`，首次发布保持关闭，后续由 `gameplay.enabled_modes` 显式启用。新家园禁止来访，房主可改为好友直接进入（`friends_open`）或允许好友申请（`friends_request`）。房主离线后，好友可按原许可进入或停留。家园仍可在房主参与主线时开放。

家园和主世界各有自己的世界 ID。访客凭据绑定到获准的世界和地图范围。首次跨世界来访记录实际出发场景和权威坐标，连续来访和秘境集合时仍保留原点。主动返回直接签发原场景的入场票，来访原席已释放时则通过续玩恢复。解除好友关系会作废依赖该关系的家园批准、席位和编辑权。房主可独立授予编辑权，拥有当次许可的好友可在房主离线时布置。[真实房间验收](../../server/game/native/dungeon_party_windows_test.go)

家园场景不配置战斗目标，快照不含角色血量。家园离席保存位置，冒险血量仍取自主世界角色存档。已接受本世界秘境邀请的队员可从当前家园席位准备。开场后凭确认名单先领入口集合票，再取得秘境席位。每一步都校验会话与原席，重试复用原票。[家园与秘境联测](../../server/game/native/dungeon_party_windows_test.go)

## 家园家具

玩家从已确认的共享背包摆放家具。服务端验证有效家园席位、摆放权限、角色附近可达地面和该位置是否已占用。收回时仍需有效席位和可达距离，按当时持有人判断归属。两种操作都在同一个事务修改布局、库存和资产流水，并用请求键保存回执。

家具摆在地上时是一件布局物品。访客仍拥有本次来访摆放的家具，房主也需等该次来访结束才能收回。数据库在来访凭据改变或删除时自动解除布局的来访引用，家具继续摆在原处并转归房主。主动离开、资格作废、断线无法再接原席都遵循该规则。集群宿主中断后保留现有的 75 秒来访恢复期，独立宿主重启会结束其上一进程的来访。账号存档包含房主已拥有的家具与朝向。

林地家园的宝箱提供两个花盆。布局走家园的低频探索查询，玩家可在自己场景的兴趣范围内看见家具。客户端负责布置预览和回执表现。[家具联测](../../server/game/native/world_lifecycle_windows_test.go) · [存档回归](../../server/game/world_lifecycle_postgres_test.go)

## 关键遭遇和个人掉落

远征地图可在 `critical_encounters` 里指定一次性遭遇。`key` 是存档使用的稳定标识。`guard` 从 1 开始对应地图里的守卫顺序。`reward` 可专门配置物品，省略时取地图的 `drop`。`drop_audience` 省略时采用地图的分配方式。关键遭遇奖励走直接发放，溢出部分寄往游戏内邮件。发布后应保留已使用的遭遇键。[发放与恢复](INVENTORY.md#发放与恢复)

房间在击倒时确定战斗贡献和奖励名单，交给宿主日志后继续战斗。PostgreSQL 按世界、地图和遭遇键去重，提交世界完成标记、战斗收据和个人奖励。直接发放时一并写入库存与资产流水。结束来访保留已分配的资格，提交时仍会跳过被封禁或注销中的账号。关键遭遇的所有贡献者均失去资格时，房间复位该次遭遇。

现有实现中，房主重新登录并派发新席时刷新当前地图，接回仍有效的原席时延续原战斗。同世界传送返回时，权威房间在 Boss 警戒范围内核对是否仍有在线存活队友。访客重进保留 Boss 当前状态。刷新写入出生点记录，已经生成的兑换点沿用原期限与资格。新确认的参战者判定和待调整路径见玩法需求及差异清单。[Boss 联测](../../server/game/native/world_boss_windows_test.go) · [Boss 遭遇规则](../requirements/EXPLORATION_REWARDS.md#大世界-boss-领奖) · [待调整的实现](REQUIREMENTS_GAPS.md#规则确认后的实现差异)

永久主世界的主地图和附属地图都能配置地面素材。固定掉落用 `drop`，分档条目可以用 `direct: true` 直接发放。普通怪的地面素材和 Boss 兑换资格在击杀 tick 冻结，收集当前地图和同宿主同世界关联地图已入场、仍可续接的席位。仅预订的席位没有资格。地面素材以同一随机结果分给每名合格玩家，直接发放与战斗贡献仍按对应玩法和实际交战地图计算。个人掉落按世界、地图、位置和领取角色保存，地图重开保留原位置和 20 分钟的原定期限。拾取按掉落 ID 受理，物品、资产流水和收据同事务提交。 [探索存档与掉落](DATA.md#探索地图与掉落)

记录地图变化的个人世界按地图和出生键保存击败事实和冷却。地图用 `ordinary_guard_respawn_seconds` 设置默认刷新时间，用 `guard_spawns` 覆盖各个出生点。平面图按 `guard_spawn_keys` 给出生点命名，三维图也可使用各区域的守卫键。修改出生位置时应保留原键。明确配置 `respawn_seconds: 0` 的出生点在击败后持续关闭，其他出生点从持久截止时间恢复计时。首次条件使用 `requires_chest` 和 `requires_mechanism`，全满足后等 `initial_delay_seconds`。省略前置条件时从地图首次打开计时。计时完成后在附近区块需要模拟时生成守卫。林地和石室默认冷却为 120 秒。 [地图配置](../../server/game/exploration/layouts.json) · [普通怪刷新设计](GAMEPLAY_DESIGN.md#普通怪刷新)

## 房主宝箱与共享采集

地图的 `collection_nodes` 登记节点键、名称、类型、位置、交互半径和奖励。`chest` 仅世界主人可以开启，同一世界地图上的节点只打开一次。`gather` 允许同房拥有有效席位的玩家采集，`respawn_seconds` 从实际采集时的数据库时间计算。采集者拿到该世代唯一的一份奖励。房主授权编辑共享机关与领取权限分别判断。[地图示例](../../server/game/exploration/layouts.json) · [权限与结算](../../server/game/exploration_collections.go)

探索状态的 `nodes` 返回视野内可交互的房主宝箱和共享采集节点的世代、可用状态与刷新时间。Godot 按 F 可开箱或采集。服务端核对权威位置、存活状态和席位，在同一事务提交节点进度、奖励、流水和收据。调用使用视图里的 `generation`，同角色重试已成功的世代返回原收据。冷却到期后才能领取下一世代。地图重开和换角色沿用节点原来的进度。[领取事务回归](../../server/game/exploration_collections_postgres_test.go)

### 共享机关与上锁宝箱

`world_objects[].opens_door` 可以为某个机关指定一个地面碰撞矩形。房主或有编辑权限的访客按 F 激活机关后，房间解除对应碰撞。附近队友会收到门所在区块的权威状态，可以马上穿过。地图的 `collection_nodes[].requires_mechanism` 可以引用同地图的机关键。探索状态通过 `locked` 表示前置条件，通过 `ready` 表示当前角色可领取。服务器在发奖事务里重新检查该世界的开启状态、领取权限和可达性。

首发的门开启后在该世界永久保持开启。传送门、机关和采集交互都检查角色与目标之间的静态墙体和仍关闭的门。林地示例把机关放在遗迹入口外，把上锁宝箱放在门后。两席签名 GNS 回归覆盖两人穿过已打开的门、房主领箱、访客采集，以及重开世界后保留机关和刷新状态。[林地地形与机关配置](../../server/game/exploration/layouts.json) · [两席回归](../../server/game/native/personal_puzzle_windows_test.go)

## 主地图与附属地图的战斗交接

林地和石室属于同一远征。正常通过入口和返回门时，目标房沿用角色当前血量、近战冷却和两张地图共有的投射物技能冷却。目标属性降低生命上限时，会把血量截到新的上限。临时战斗 Buff、待执行的近战攻击、未释放蓄力和该席位的守卫伤害贡献随源房离席清理。已经射出的箭保留发射者和发射数值，在原地图推进到碰撞或到期。冷却依据两房的 tick 频率换算，交接时未参与模拟的时间不消耗剩余秒数。单独的小游戏使用各自的入场与离场规则。

源房在同一个 tick 边界复查条件、取出最后一次已完成的角色状态并退席。目标房的票据携带身份与席位，战斗状态由服务器安装到对应的目标预留位。目标票据在持久席位交接完成后交给客户端。同一请求重试使用同一张票，目标已满或源房复查拒绝时原席位继续有效。交接中途失去宿主时沿用已存世界和安全重进规则。[过图取票](BACKEND.md#玩法与可见性)

永久三维地图使用同一交接流程，传送入口、共享门和信标按实际 XYZ 检查。下属地图沿用房主、世界 ID 和权威节点，并按各自的地图键保存变化。[三维配置](../network/SPATIAL_WORLD.md#永久地图与安全落点)

## 断线与宿主更替

短时掉线先按模式的重连窗口尝试回原席位。集群启用 `gameplay.expedition_recovery` 后，个人世界顶层房在宿主失效时先尝试从已完成 tick 的检查点续跑。新宿主用同一 `world_id`、房间 ID、epoch 和席位恢复权威。Godot 通过账号接口查到新宿主，用原凭据重接，收到当前位置、战斗、机关和投射物的可见基线。进度以最近有效的检查点为准。

另一台设备确认接管后，用新会话查询 `GET /v1/rooms/{room}/session-handoff/{character}`。返回房间接入地址和原席的续接期限，客户端用登录响应的 `resume_token` 续接。`409 seat_recovering` 表示宿主正在准备检查点恢复，可以在期限内重查。接管时已经断线的席位沿用原期限。原席无法恢复时按正常的存档流程续玩。[双设备登录](ACCOUNTS.md#双设备接管)

检查点不可用时，客户端可提交旧房间 ID 和原角色身份，沿用同一个登录会话重新入场。后端等旧权威退出，在健康宿主上重新打开该 `world_id`，给原来具备访问权且保留恢复资格的角色签发各自的新票。访客可在原宿主失去租约后 75 秒内申请重进。目录清理过期宿主或原房间时保留截止时间，房主还在恢复期限内时访客可以先入场。各人优先使用自己在该世界记录且仍可用的安全点，再尝试有效信标。已提交的机关、关键遭遇和奖励继续生效，进行中的战斗从新房初值开始。顶层原地接管适用于权威检查点能完整验证的房间，子地图和跨房中断沿用过图回执及重进。显式离开或被房主撤权后，符合条件的玩家按离场规则返回自己的世界。[原席重连协议](../network/PROTOCOL.md#自动重连原席位) · [安全点规则](../requirements/PLAYER_SAVE.md#安全点) · [重进落点验收](REQUIREMENTS_GAPS.md#修复与验收记录)

房间运行故障时，客户端收到 `ROOM_FAILED` 并提示玩家正在安全重进。失去宿主租约时会先尝试接回原席。退役房间的未结算有序结果给原日志留 30 秒重试窗口，包括关键战果和普通守卫的刷新登记。到期后，重新开房会在 PostgreSQL 记录已放弃的旧 tick，从已提交的世界存档重进。若原日志之后恢复，归属于这些 tick 的战果也不会再次结算。[退役战果恢复](../../server/platform/backend/personal_world_recovery.go)

## 客户端接口

| 请求 | 用途 |
| --- | --- |
| `GET /v1/personal-worlds` | 列出自己拥有及受邀访问的世界。 |
| `GET /v1/player-save/world-visits` | 查询本账号发出与收到的待处理申请。 |
| `GET /v1/personal-worlds/maps` | 当前启用的独立来访地图和各自的世界模式。 |
| `POST /v1/player-save/world-visits/{owner}/enter` | 用访客存档的主角取得好友当前主世界的入场票。按房主当前设置检查直入资格或当次批准。 |
| `POST /v1/player-save/world-visits/{owner}` | 申请访问目标账号存档当前的主世界。 |
| `GET /v1/player-save/world-visits/current` | 获得已准备好的主世界过图票。客户端收到 `world_visit_ready` 后查询。 |
| `POST /v1/player-save/world-visits/current/return` | 从来访场景返回最初的出发世界和位置。 |
| `POST /v1/player-save/world-visits/{owner}/maps/{map}` | 向目标账号申请来访指定家园。 |
| `POST /v1/player-save/world-visits/{owner}/maps/{map}/enter` | 从当前主世界或家园出发，领取目标家园入场票。主人填自己的账号 ID。好友是否需要先申请取决于该地图的档位。 |
| `GET/PUT /v1/personal-worlds/{world}/maps/{map}/visit-policy` | 房主读取或提交家园档位。设置时提交 `policy`。 |
| `PUT /v1/personal-worlds/{world}/maps/{map}/editors/{account}` | 房主提交 `can_edit` 修改好友对该地图的编辑权。 |
| `PUT /v1/personal-worlds/{world}/visit-requests/{account}` | 房主提交 `allow` 表示同意或拒绝当次来访。 |
| `DELETE /v1/personal-worlds/{world}/visit-requests` | 申请人撤回自己的申请。 |
| `PUT /v1/personal-worlds/{world}/maps/{map}/visit-requests/{account}` 或 `DELETE /v1/personal-worlds/{world}/maps/{map}/visit-requests` | 房主同意或拒绝当次家园申请，申请人可撤回自己的家园申请。列表中的 `map_key` 指定上述地图。 |
| `PUT /v1/personal-worlds/{world}/visit-policy` | 房主提交 `policy` 保存来访偏好。列表返回 `visit_policy` 和实际准入 `visits_open`。 |
| `POST /v1/rooms/{room}/home-furniture` | 发送 `Idempotency-Key` 和 `character_id`。摆放用 `operation: "place"`、`item`、`position: {"x":0,"z":0}` 和可选整数角度 `heading`。收回用 `operation: "reclaim"` 和 `furniture_id`。探索状态查询返回家园编辑权限、可见家具和逐件收回权限。 |
| `POST /v1/personal-worlds/{mode}/open` | 提交 `character_id`，打开自己的世界并取票。 |
| `POST /v1/player-save/continue` | 由服务端按剧情、回程和存档地图提供续玩席位。已存的整队阵亡会按当前世界的复活规则处理。 |
| `PUT /v1/rooms/{room}/revival-points/{point}` | 请求体为 `{"character_id":"…"}`。房主本人在信标范围内交互，成功返回 204。 |
| `PUT /v1/rooms/{room}/revive` | 请求体为 `{"character_id":"…"}`，并发送 `Idempotency-Key`。全队阵亡后确认复活，同图由快照更新，跨图返回 `{"grant":…}` 供客户端接入目标地图。同一过图请求的重试使用原键取回入场票。 |
| `GET /v1/player-save/revival` | 收到 `revival_ready` 后，用原登录会话领取自动复活的跨图入场票。过期或已入场时返回 404。 |
| `POST /v1/personal-worlds/{world}/recover` | 提交原 `character_id` 及 `room_id`，取得替换票。等待旧权威退出时返回 `409 world_recovering`。因房主离线结束的访客席位返回 `409 world_owner_offline`，访客由存档返回自己的世界。 |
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
