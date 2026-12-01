# 首版玩法服务端设计

[玩家进度](../gameplay/PLAYER_PROGRESSION.md) 和 [世界与地图](../gameplay/WORLDS_AND_MAPS.md) 定义玩家规则。以下设计用于把规则接进现有房间、领域事务和发布流程。

## 数据和运行职责

| 所有者 | 权威数据和入口 |
| --- | --- |
| 账号与游戏访问 | 身份服务管理账号会话与席位授权代次，作为后续显式接管的权威。游戏层在账号开通事务中建立存档和教程。 |
| 玩家存档与任务 | 游戏层拥有当前世界、地图位置、人物生命值、任务节点、玩家等级与世界档位。切主线、暂停及恢复普通任务应共用该账号的串行写入口。 |
| 世界和房间 | 世界层持久化地图状态，房间拥有实际在线成员、角色控制权、战斗和空间可达性。游戏按地图分类提供来访政策。门、家园、刷新时间和奖励点按对应场景归属写入。 |
| 资源与奖励 | 玩法用权威事件决定收集资格和奖励归属，资产层在同一事务修改余额、库存和账本。跨域结算继续使用现有结果回执和幂等键。 |

新状态进入当前 v1 建表和发布合同。正式宿主从空库使用同一套定义。地图、怪物出生点、任务目标、货币和物品引用使用稳定内容标识。

## 首轮交付

### 自己的永久副地图续玩

在同一个检查点事务保存最近可控角色、`resume_map_key` 和该角色在自己永久世界的地图坐标。玩家在大厅换编队时，新领队继承这张地图的落点。安全返回锚点单独维护，访客或临时玩法离场后用它回自己的世界。续玩先处理剧情和复活，普通续玩使用保存的地图键选择主地图或副地图的现有取票入口。服务器使用当前地形和机关状态重新校验落点，失效时改用世界安全位置或目标地图营地。

客户端的「进入我的世界」和登录后的剧情续接都调用 `POST /v1/player-save/continue`，服从服务端选定的地图。

### 世界收集的所有权

在事件存档事务里裁决交互资格。世界宝箱由 `world_states.owner_id` 决定资格，领取状态的键是世界、地图和节点。采集点的当前世代和冷却在世界、地图和节点上共享。每世代只有一笔成功的领取与发奖，已提交的同一领取请求可以读回原回执。

服务端视图从同一份状态读取附近可见节点。访客可看到共享采集状态。掉线、换角色和地图重建沿用提交过的世代和冷却。过期时按服务端时间判断，遍历地图或模拟空区均无需维护倒计时。已发奖的回执继续保留领取者、资产键与时间。

### 普通怪刷新

记录变化的个人地图按世界、地图和稳定出生键保存普通怪的刷新时间。怪物被击败后，权威宿主通过现有结果链路在 PostgreSQL 登记到期时刻，和本次击杀的奖励记录一起提交。无掉落的出生点也可以配置刷新。新房在目录发布事务中读未到期的记录，按房间频率换算剩余 tick，离线期间计入冷却。首步数据随回放记录，区域需要计算时复用现有的按需加载。

同一个击杀结果重试复用原时间，临近关房的有序结果通过现有重开屏障结算。旧权威的延迟交付由已有的房间代次校验。使用整房检查点续跑时，从镜像恢复驻留怪的血量和剩余模拟 tick。首轮启用林地与石室的普通守卫，默认刷新间隔都是 120 秒。

## 主线与来访

普通主线在自己的永久世界按配置的地点交互进入。入口复核房间权威、角色、贴近交互点的已提交位置和访客席位。专用任务世界使用同一条主线的进入许可。新手教程在建号事务中自动进入。

查询访客席位与暂停来访使用同一把世界行锁。还有有效访客席位时拒绝进入主线。进入时在同一事务中打开 `player_main_quest_runs` 的参与记录、暂停该世界的访客准入，并使已经签发的访客权限凭据失效。完成主线或退出允许中止的主线时关闭记录，并恢复房主保存的来访偏好。[个人世界准入](PLAYER_WORLDS.md#访客与持久写入)

主线和支线进入、退出及节点完成共用玩家存档行锁。主线参加期间，支线视图显示 `paused` 并保留节点和计数。支线的延迟战斗结果以宿主记录的事件发生时间判断当时是否暂停。当前参与的主线随下线保存，继续游玩时先选主线当前节点的地图，再恢复已开始的对话。[任务事务回归](../../server/game/player_progression_postgres_test.go) · [真实宿主的主线与来访](../../server/game/native/world_lifecycle_windows_test.go)

## 本地拾取与背包确认

Godot 的地面拾取、开箱和采集可在交互时立即显示取得效果，并在背包显示待确认条目。玩家可继续移动、战斗和拾取。同一物品的可用数量以权威库存为准，装备、消耗、交易只能使用已入账的数量。服务端拒绝时取消待确认条目并重读角色视野内的掉落或资源。双 Godot 客户端验收故意阻塞了掉落结算，检查确认前的背包和交易列表，并核对恢复后只入账一次。[掉落交互](../gameplay/WORLDS_AND_MAPS.md#世界如何留下变化) · [双客户端验收](../../server/game/native/expedition_seam_windows_test.go)

## 后续接入

| 用例 | 接线和验收 |
| --- | --- |
| 地图来访与家园 | 继续接地图级来访档位、当次审批、主人在线条件和离线家园例外。编辑另发能力，家具自带时保存原持有人，结束来访在同一事务转交留下的家具和产权。 |
| 任务目标来源 | 任务怪用稳定出生点或任务来源判定目标，通行证、成就独立消费权威玩法事件。 |
| 账号接管 | 登录认证后允许显式接管当前游戏会话。切换访问代次时先撤销旧链接，再为本账号签发原席凭据。测试原会话不可再控制，新客户端继续同一趟挑战。 |
| 世界等级与成长 | 玩家经验、最高解锁档位、当前档位与下一次允许调整时间同时进入存档。自动升档必须成功刷新冷却。手动降档需要单人和有效时间。普通怪物每次遭遇确定联机强度。把试玩宝箱中的直接角色经验改为背包材料。重复获得角色的次数由角色获取用例持久计数，材料消耗与命座提升同事务，超额发抽取道具和指定账号积分。装备预设保存物品实例引用，销毁事件清理所有相关槽位。 |
| 秘境与复活 | 用例入场时确定单人、本世界组队或公开匹配，以及每席返回锚点。副本结束后按许可和主人在线状态决定落点。死亡后先完成模拟 tick 的技能与延迟复活，再判失败或进入再战确认。再战消耗回执和开局状态的恢复用同一个决定。信标范围、解锁与最近使用点由地图和当前世界裁决。 |
| 个人掉落与奖励点 | 普通地面掉落在生成时绑定房间成员和拥有者，领取仍查本实例、到期时间、原领取状态和距离。秘境奖励点的资格与消耗按玩家的持久回执防重，直接奖励写背包。 |

## 首轮验收

- 用第二个 HTTP 节点进入同世界的副地图并完成剧情，再移动、离场、重登。新的 GNS 基线返回离场时的位置和血量。真实库回归也覆盖访客安全返回、换编队、编队复活和账号档案恢复。[世界生命周期联测](../../server/game/native/world_lifecycle_windows_test.go) · [存档事务回归](../../server/game/player_progression_postgres_test.go)
- 同一世界的两个玩家并发采集，只有一次成功入账。赢家重试取回原回执。失败回滚后另一玩家能领取同一世代。换角色、重开地图和独立世界的状态各按所属世界读取。双人签名 GNS 联测核对房主宝箱、访客采集和持久机关。[采集事务回归](../../server/game/exploration_collections_postgres_test.go) · [双人联测](../../server/game/native/personal_puzzle_windows_test.go)
- GNS 连接击倒普通守卫后离场并重开，确认冷却内守卫未出现，到期后从配置点满血刷新。真实库测试覆盖击杀重投与掉落写入失败后的回滚，模拟回归核对检查点恢复剩余 tick。[击杀结果回归](../../server/game/expedition_encounters_postgres_test.go) · [检查点回归](../../server/game/native/expedition_encounter_reset_test.go)

服务端和平台常规 Go 测试以及 Godot C# 编译已通过。Windows 可以使用临时 PostgreSQL 和签名 GNS 重跑首轮联测。

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/spatial-bridge/Release/astra_native.dll --client -- ./game ./game/native -run '^(TestPostgres(WorldCollectionClaimsHaveOneOwnerAndGeneration|PlayerSafeReturnHealthAndRosterRevival|PersistentWorldScopesRoundTrip|PersonalWorldSharedDoorAndResourceRefresh|ProductionWorldLifecycles|OrdinaryGuardRefreshCommitsWithDrops)|TestExpeditionInheritedCooldownSurvivesCheckpoint)$' -v
```

## 主线和拾取验收

主线用例通过真实 GNS 席位进入访客世界，在访客离开前后分别尝试进入主线。完成剧情后核对来访开关，另一组 PostgreSQL 用例检查支线计数和延迟战果。拾取用例同时运行两个 Godot 进程，用数据库锁暂停奖励入账。正常视图的移动、待确认背包和结算后的材料使用都有断言。

```powershell
$env:ASTRA_TEST_GODOT_EXE = 'C:/public/Godot_v472/Godot_v4.7.2-stable_mono_win64_console.exe'
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/spatial-bridge/Release/astra_native.dll --client -- ./game ./game/native -run '^TestPostgres(QuestNodesAndDefeatsSurviveReentry|ProductionWorldLifecycles|GodotExpeditionPursuitAcrossOneRoomSeam)$' -v
```

本轮更新当前 v1 初始表。需要试玩新版本时，按预发布流程为它创建空 PostgreSQL 库并运行 `astra migrate`。[持久化数据规则](DATA.md)
