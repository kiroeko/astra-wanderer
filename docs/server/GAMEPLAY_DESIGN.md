# 首版玩法服务端设计

[玩家进度](../gameplay/PLAYER_PROGRESSION.md) 和 [世界与地图](../gameplay/WORLDS_AND_MAPS.md) 定义玩家规则。以下设计用于把规则接进现有房间、领域事务和发布流程。

## 数据和运行职责

| 所有者 | 权威数据和入口 |
| --- | --- |
| 账号与游戏访问 | 身份服务管理账号会话与席位授权代次，负责显式接管。游戏层在账号开通事务中建立存档和教程。 |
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

查询开放地图的访客席位与暂停来访使用同一把世界行锁。开放地图还有有效访客席位时拒绝进入主线。进入时在同一事务中打开 `player_main_quest_runs` 的参与记录、暂停开放地图的访客准入，并使该范围内已经签发的访客权限凭据失效。完成主线或退出允许中止的主线时关闭记录，并恢复房主保存的来访偏好。[个人世界准入](PLAYER_WORLDS.md#访客与持久写入)

主线和支线进入、退出及节点完成共用玩家存档行锁。主线参加期间，支线视图显示 `paused` 并保留节点和计数。支线的延迟战斗结果以宿主记录的事件发生时间判断当时是否暂停。当前参与的主线随下线保存，继续游玩时先选主线当前节点的地图，再恢复已开始的对话。[任务事务回归](../../server/game/player_progression_postgres_test.go) · [真实宿主的主线与来访](../../server/game/native/world_lifecycle_windows_test.go)

永久世界的开放地图可以设为所有人可申请、好友可申请或禁止来访。Astra 的来访以逐次批准为准。目录在同一事务把当次批准转换为绑定登录和角色的来访凭据。准备席位期间同一会话可重试，主动离席和席位结束时凭据随访客席位清除。关闭来访作废还未使用的批准和已经签发的访客凭据，改为仅好友可申请时保留好友已获的权限。[单次批准竞争验收](../../server/platform/backend/personal_world_visits_postgres_test.go) · [真实来访档位验收](../../server/game/native/world_lifecycle_windows_test.go)

开放地图的房主在线要求由游戏的地图定义开启。宿主按现有在线租期检查有客席的房间，在同一事务作废离线房主的访客凭据并发布席位变更。仍连接的访客收到 GNS 离场原因，已断线的访客重进时读取同一原因。客户端再从自己的存档继续，服务端根据存档选择安全落点。[Godot 自动返回验收](../../server/game/native/visitor_offline_windows_test.go)

家园使用同一存档世界的独立地图席位。房主可以禁止来访、开放好友直接进入或只接受好友申请。主线进入和野外客席取消只检查默认来访范围，家园继续按自己的策略运行。编辑写入与家园席位、当前会话及房主的编辑授权在同一事务复核。[家园准入](PLAYER_WORLDS.md#家园准入)

家园家具由玩法层保存。摆放和收回使用角色的共享背包，库存、流水、布局与请求回执同进同退。访客家具引用当次来访凭据。连接在恢复期限内可以接原席，来访失效时数据库在同一个事务解除引用，家具归房主。玩家存档导出家园档位及房主已拥有的布局。[家园家具](PLAYER_WORLDS.md#家园家具)

## 双设备接管

新设备先验证密码，再确认是否接管当前登录。确认时在同一事务签发新会话、撤销旧会话，并把仍有效的席位及本次来访绑定到新会话。宿主在 tick 边界更新原席的续接凭据和控制权。新设备沿用原角色、队伍、动作记录与战斗状态。旧设备收到会话替换通知后回到登录页。[登录与接管接口](ACCOUNTS.md#双设备接管)

已断线席位沿用原恢复期限。宿主崩溃后，恢复者读取持久的凭据摘要，更新检查点中的续接凭据后再发布房间。原席已结束时，客户端按存档续玩。验收覆盖双 Godot 客户端的取消和确认、进行中的多人战斗接手，以及原宿主强停后续接新权威。[双 Godot 验收](../../server/game/native/game_device_windows_test.go) · [真实多人秘境验收](../../server/game/native/world_lifecycle_windows_test.go) · [真实宿主故障验收](../../server/game/native/authority_failover_windows_test.go)

## 任务来源和玩家目标

守卫战果记录地图、稳定出生键、发生时间和贡献角色。任务按该账号当时已进入的节点、地图和出生键计数。无奖励的守卫也可以推进任务。专用任务地图可以配置自己的怪物组。机关目标核对当前世界已经持久化的指定机关，地图回收后依然沿用这些进度。

专用任务地图的每个节点可声明当前启用的守卫出生点。切换节点时，任务进度和房间应应用的策略在同一 PostgreSQL 事务提交。结束或退出专用任务地图时，同一事务记录关闭要求。宿主优先立即应用，并在请求断开或暂时超时时补发。新宿主从检查点恢复后重新核对最新策略，旧回执无法覆盖更新的房间状态。正在关闭的任务房会拒绝再次入场。区块按需激活本阶段守卫，停用的守卫保留已有生命值和位置，结束其尚未落地的近战动作。上阶段的迟到战果不能推进新节点。[存档与投影故障验收](../../server/game/quest_guard_stages_postgres_test.go) · [阶段切换及检查点验收](../../server/game/native/expedition_guard_stage_test.go) · [GNS 联测](../../server/game/native/world_lifecycle_windows_test.go)

任务的活动范围和换人限制绑定房间席位。主动或阵亡切换角色时，新的受控角色继续遵循该席的最新任务修订。[切人交错回归](../../server/game/native/formation_expedition_test.go)

通行证和成就从权威的击杀、采集或开箱、机关激活和任务完成事件读进度。目标按开始和结束时间、地图及内容来源筛选，按发生时间判断有效性。每个账号在同一个目标下只消费一次同一事件，多名出战角色的贡献合为一份。剧情期间照常消费符合条件的事件。服务端在一个事务写入目标计数和去重记录，账号档案保留计数及完成时间。[目标配置](CONFIGURATION.md#世界与任务) · [真实数据库回归](../../server/game/player_objectives_postgres_test.go)

## 本地拾取与背包确认

Godot 的地面拾取、开箱和采集可在交互时立即显示取得效果，并在背包显示待确认条目。玩家可继续移动、战斗和拾取。同一物品的可用数量以权威库存为准，装备、消耗、交易只能使用已入账的数量。服务端拒绝时取消待确认条目并重读角色视野内的掉落或资源。双 Godot 客户端验收故意阻塞了掉落结算，检查确认前的背包和交易列表，并核对恢复后只入账一次。[掉落交互](../gameplay/WORLDS_AND_MAPS.md#世界如何留下变化) · [双客户端验收](../../server/game/native/expedition_seam_windows_test.go)

同一按键有多个掉落候选时，试玩客户端先检查到掉落点的遮挡，再选择最近可达的一份。近战自动瞄准优先选当前攻击距离内且无遮挡的敌人，命中仍以服务端结算为准。

### 掉落资格和有效期

守卫倒下时记录已入房的席位，包含仍保留原角色的重连席。`drop_audience` 默认是 `room`，为这些玩家各留一份。`finisher` 只分给打出最后一击的玩家。地面掉落归各自领取者，作用域包含房间、epoch、地图和世界。原地接管保留该实例。若世界重开了新房间，上一实例的地面物品随之结束。未领掉落到期后分批清理，已领收据留给重试及审计。

关键遭遇默认直接发到背包。场景完成、每个领取者的发放收据、背包和资产流水在同一事务提交。可以将非重要的遭遇奖励配置为限时地面掉落。临时地图按活动或任务的结束规则发放奖励，普通守卫不生成地面掉落。[个人世界掉落](PLAYER_WORLDS.md#关键遭遇和个人掉落) · [实例与入账回归](../../server/game/exploration_loot_instance_postgres_test.go)

## 玩家经验与世界等级

玩家经验归账号存档。任务完成、采集或开箱及机关激活可以配置 `player_xp`，沿用各自的持久收据和事务，重试只加一次。玩家等级由累计经验得出，世界的最高解锁档和当前档分别保存。新档在同一次经验写入中立即生效并重开 24 小时冷却。

房主手动选择最高解锁档或低一档。改档事务先锁住该账号的永久世界，再查看访客席位与可调整时间。预留或已入场的有效客席都会挡住改档。重复提交当前档只读取结果，不延长冷却。位置和生命值保存只改续玩数据，账号档案会记录等级和冷却。[数值配置](CONFIGURATION.md#玩家等级和世界等级) · [事务验收](../../server/game/player_world_level_postgres_test.go)

永久世界的探索守卫在每次遭遇开始时锁定世界档位及该地图已连接席位数。开战输入是权威守卫的首次追击或攻击、有效的玩家近战起手或投射物命中。区块唤醒只准备守卫。空闲守卫会把当前的预期生命和伤害同步给客户端，供首次攻击的本地预测使用。C++ 保留已开战守卫的生命上限、伤害及档位，休眠和房间检查点沿用这些值。普通怪刷新后重新确定强度。客户端用快照的当前掉落数量做本地表现，结算用该守卫锁定的档计算数量，再按击杀 tick 的个人资格分发。日常模拟不会查询 PostgreSQL。[冷区与检查点回归](../../server/game/native/expedition_scaling_test.go) · [双宿主 PostgreSQL 与 GNS 验收](../../server/game/native/world_combat_windows_test.go)

首次开房从世界房主的存档读取档位和修订，随第一拍记录。任务、采集物、机关奖励与手动改档在提交后向已开的地图发送修订。宿主每秒合批补读以覆盖发送中断，迟到修订不能覆盖新档。成长记录归玩家存档，房间仅保存开始新遭遇所需的投影和当前战斗的已锁定值。[数值配置](CONFIGURATION.md#开放世界遭遇强度)

### 角色养成

探索奖励先提交到背包。角色成长读取账号在主角席位上的已入账材料，玩家选中培养对象后主动使用。每次操作在同一事务消耗材料、增加选中角色的经验并保存操作收据。新手教程和世界事件配置的玩家经验继续按账号累计。Godot 的「角色成长」显示每种材料的可用份数，可对选中角色使用一份。[角色成长](FIRST_RELEASE.md#角色成长) · [独立角色与共享背包回归](../../server/game/growth_postgres_test.go)

角色获取根据同一模板的累计次数处理。首次创建 1 级实例，后续六次各发一份专用命座材料，从第八次开始发出一次抽取所需道具和指定积分。获取与命座提升各有独立回执。第八次的故障注入验证了扣费、次数、到账和回执一起回滚，并发同键重试只发一次。[角色获取与命座回归](../../server/game/growth_postgres_test.go)

装备和预设保存在所属角色。预设引用稳定装备实例，编队保存成员的预设选择，在正式入场时解析为战斗属性。装备等级归实例，销毁在同一写入清空相关槽位。存档导入重映射编队中的角色 ID，装备和预设 ID 保留在该角色的存档中。[配装、材料与档案回归](../../server/game/growth_equipment_postgres_test.go)

好感度按权威模拟的实际操控时间计算。每个 tick 只为在线席位当前操控且存活的角色累计，退场中的角色和断线保留的席位暂停。一段入场内的累计随模拟检查点保存，持久事务只消费超过上次水位的部分。换地图或释放后重新入场获得新计数段，账号档案保存总时间。[切人与断线回归](../../server/game/native/formation_expedition_test.go) · [事务与恢复回归](../../server/game/character_bonds_postgres_test.go)

当前操控角色阵亡后，战斗服在下一拍沿编队顺序切到下一名存活角色，原角色按退场规则继续保留自己的战斗因果。锁定主动换人的地图也执行这条规则。客户端用权威状态区分等待接手和全队阵亡，复活交互只在全队倒下时开放。[阵亡接手回归](../../server/game/native/formation_expedition_test.go)

技能等级由角色模板绑定动作及升级材料。升级只影响配置的近战动作或单个投射物动作。正式入场将已保存的技能等级解析为战斗属性，房间检查点保留本次入场的投射物加成。客户端直接用快照里的有效伤害预测命中效果。[技能事务回归](../../server/game/growth_skills_postgres_test.go) · [战斗恢复回归](../../server/game/native/expedition_projectiles_test.go)

## 信标安全区、存档和队伍复活

地图信标的圆形范围同时用于守卫避让、守卫命中裁决和队伍恢复。守卫也不能在一步中跨过安全区。队伍当前身体在范围内停留满一秒模拟时间后，按房主当前世界等级恢复整支出战编队。恢复覆盖已倒下和退回后台的角色，血量上限按各角色自身属性计算。离开或断线后结束本次恢复计时，宿主检查点保存仍在进行的计时。房间通过原有角色检查点保存生命值。[数值配置](CONFIGURATION.md#重生信标) · [模拟复验](../../server/game/native/formation_revival_test.go) · [PostgreSQL 与 GNS 联测](../../server/game/native/world_beacon_windows_test.go)

自动解锁信标在房主进入安全区时记录。手动解锁要求房主到场并交互，随后再次进入时也会更新到访时间。记录按世界、地图和点位独立保存。用权威模拟记录的发生时间排列先后，迟到的旧事件不会覆盖较新的落点。房间 tick 产出到访记录，由现有持久结果流程写入数据库。访客可在安全区恢复自己的编队，房主的信标记录由房主更新。[存档顺序和档案恢复回归](../../server/game/world_beacons_postgres_test.go)

团灭后传回信标需要玩家明确确认。离线和继续游玩保留已存的阵亡状态。永久世界按当前房主的记录选择仍配置、且该席允许前往的最近信标。在同一张地图直接移动并恢复该队伍，跨地图由现有过图交接保留身份、准备满血编队并发放目标地图席位。新手教程、限制传送的任务和没有可用信标的情况原地复活。[复活接口](PLAYER_WORLDS.md#客户端接口) · [跨地图和新手教程联测](../../server/game/native/world_revival_windows_test.go)

## 秘境组队和回程

本节记录当前服务端行为。玩家规则见[秘境玩法定义](../gameplay/WORLDS_AND_MAPS.md#秘境)。

有秘境配置的活动使用独立的临时战斗地图。单人和公开匹配走现有活动入口。本世界组队由房主在配置的入口发起，只能邀请已在同一张地图连接的玩家。各自靠近入口确认后，房主开局。邀请和开局后的取票各有九十秒时间。已接入的玩家沿用秘境的原席重连规则。

本世界队伍开局时，入口地图的宿主开一个私有实例。它拥有自己的怪物、位置和模拟状态，独立于永久世界存档。入口和秘境之间用原有过图回执交接一份席位，保留编队及每名角色的生命值，重置即时技能效果和冷却。同一次取票或回程重试可取回原票。实例有人或有待接入的席位时保留入口地图。普通公开队列独立分配实例。

每趟秘境按实际分配的队伍人数开场。首位玩家入场后进入 `preparing`，所有预定席位收到并回报本趟快照后开放移动和战斗。等待期间角色留在起点，守卫保持休眠。20 秒开战宽限期满后，只要有一人就绪便可开战。[公开匹配验证](../../server/game/native/dungeon_readiness_windows_test.go)

同世界组队的取票期限同时是宿主签发新票的截止时刻。已发票各自保留原有效期。仍有预定队友可以取票或使用有效票时，全员倒下进入 `awaiting_entrants`。健康的迟到队友可以接续战斗。最后一个入场机会结束后按实际存活角色判定团灭。[同世界迟到队友验证](../../server/game/native/dungeon_party_windows_test.go)

结束或主动离开时，同世界队伍返回房主原地图的秘境入口。访客归来时仍要满足原世界来访权限，房主离线或许可失效时回自己的安全位置。单人和公开匹配直接回各自的安全位置。永久地图掉落、机关进度和玩家位置仍按各自的世界存档读取。[真实 PostgreSQL 与 GNS 联测](../../server/game/native/dungeon_party_windows_test.go)

| 玩家接口 | 用途 |
| --- | --- |
| `GET /v1/activities` | 返回可用活动、秘境入口和本世界队伍人数上限。 |
| `POST /v1/activities/{activity}/enter` | 单人开始或排公开队列，请求体提交 `play: "solo"` 或 `play: "multiplayer"`。 |
| `GET /v1/dungeon-parties` | 返回当前账号参与的邀请及开局状态。 |
| `POST /v1/rooms/{room}/dungeon-parties` | 房主提交 `character_id`、`activity`、`entrance` 和 `guests` 账号 ID 列表。用 `Idempotency-Key` 重试同一邀请。 |
| `PUT /v1/rooms/{room}/dungeon-parties/{party}/ready` | 提交 `character_id` 和 `ready`。 |
| `POST /v1/rooms/{room}/dungeon-parties/{party}/start` | 全员确认后，房主提交 `character_id` 开局。 |
| `PUT /v1/rooms/{room}/dungeon-parties/{party}/enter` | 已确认的玩家各自提交 `character_id`，取得同一个秘境的个人入场票。 |
| `PUT /v1/rooms/{room}/activity-exit` | 提交 `character_id` 离开场内活动。响应为选定回程地图的个人入场票。 |

## 秘境通关与个人奖励

秘境的 `guards` 可选填地图定义的出生键，省略时需要击败全部配置守卫。权威模拟消费实际战斗的击杀结果，记录已完成的目标，并只在最后一个目标完成时发出通关事件。同一趟的模拟回放保存这份进度。通关记录和个人资格由原有持久效果队列提交。[模拟和回放回归](../../server/game/native/dungeon_combat_test.go)

当前配置允许省略奖励，也支持 `on_clear` 直接向通关当拍在线的玩家发奖。`station` 为通关当拍已接入或正等待原席重连的玩家保留资格。晚到的玩家和还没用票进场的预约席位无法补领。奖励点在本趟实例内有效。已确认的玩法规则统一使用必配的奖励点。[资格与重试回归](../../server/game/dungeon_rewards_postgres_test.go) · [双人 GNS 联测](../../server/game/native/dungeon_rewards_windows_test.go)

场内通过 `GET /v1/rooms/{room}/exploration` 的 `dungeon` 查看已提交的通关结果和个人奖励。有资格时靠近奖励点交互，调用 `PUT /v1/rooms/{room}/dungeon-reward` 并提交 `character_id`。服务端核对原席、生命状态、交互范围和遮挡。在同一事务扣除可选的资源、发奖和确认领取。重复请求返回同一份个人回执。Godot 有价兑换先显示消耗，再单独确认。本地立即显示待确认物品，服务端入账后才能使用。[Godot 兑换验收](../../server/game/native/testdata/godot-dungeon-reward.gd)

## 秘境团灭与离场

房间完成当拍战斗后检查各席位的编队。还有存活队员的玩家会沿编队顺序自动切人。已无可操控角色的玩家可以观战或离开。全员倒下时，如果还有已分配席位的队友可以入场，挑战等待这些席位。队友入场后从当前进度继续。入场机会结束后仍无可操作角色，本趟挑战失败。最后一个守卫和队伍同拍倒下时，仍由这条规则决定结果。[模拟回归](../../server/game/native/dungeon_combat_test.go)

`GET /v1/rooms/{room}/exploration` 的 `dungeon_run.phase` 返回 `preparing`、`fighting`、`awaiting_entrants`、`failed` 或 `cleared`。挑战失败后可安全离场，回到主世界后可用该世界的队伍复活入口。[Godot 团灭与离场验收](../../server/game/native/testdata/godot-dungeon-failure.gd)

### 当前实现与秘境规则对照

| 机制 | 当前实现及待接入的规则 |
| --- | --- |
| 地图与怪物 | 已有独立的固定配置战斗地图，秘境沿用探索地图的区块网格。按秘境场地选择整图加载或分区加载仍待接入。 |
| 组队与回程 | 已有单人、本世界组队、联网匹配和各自回程。当前配置需要显式提供有效入口才开放本世界组队。开启多人时应校验至少一个本世界入口。正式玩法在确认进入时锁定参与名单和编队，需要全员入场再开打，等待超时则取消。当前准备宽限结束后部分玩家可以先开始。本世界组队在挑战中由房主主动退出触发的全队回程仍待接入。 |
| 开放和入场 | 已有准备、取票期限、任务状态和席位校验。开放时段及收尾清场、秘境解锁、个人领奖次数上限、独立的秘境队伍、出战门槛与试用角色仍待接入。 |
| 通关与失败 | 战斗地图使用指定守卫的击杀结果判定通关。剧情交互、解谜目标和单场通关时限仍待接入。 |
| 个人奖励 | 已有场内奖励点、个人资格、兑换事务和领取回执。当前通关资格取决于席位，奖励点交互再检查受控角色是否存活。玩法定义要求每个秘境必配奖励点，通关时按个人队伍存活状态登记资格，并开启三分钟领奖倒计时。 |

[秘境配置](../../server/game/dungeon_rules.go) · [活动入口](../../server/game/catalog/activities.go) · [战斗结果](../../server/game/native/dungeon_combat.go) · [奖励点结算](../../server/game/dungeon_rewards.go)

## 首轮验收

- 用第二个 HTTP 节点进入同世界的副地图并完成剧情，再移动、离场、重登。新的 GNS 基线返回离场时的位置和血量。真实库回归也覆盖访客安全返回、换编队、编队复活和账号档案恢复。[世界生命周期联测](../../server/game/native/world_lifecycle_windows_test.go) · [存档事务回归](../../server/game/player_progression_postgres_test.go)
- 同一世界的两个玩家并发采集，只有一次成功入账。赢家重试取回原回执。失败回滚后另一玩家能领取同一世代。换角色、重开地图和独立世界的状态各按所属世界读取。双人签名 GNS 联测核对房主宝箱、访客采集和持久机关。[采集事务回归](../../server/game/exploration_collections_postgres_test.go) · [双人联测](../../server/game/native/personal_puzzle_windows_test.go)
- GNS 连接击倒普通守卫后离场并重开，确认冷却内守卫未出现，到期后从配置点满血刷新。真实库测试覆盖击杀重投与掉落写入失败后的回滚，模拟回归核对检查点恢复剩余 tick。[击杀结果回归](../../server/game/expedition_encounters_postgres_test.go) · [检查点回归](../../server/game/native/expedition_encounter_reset_test.go)

服务端和平台常规 Go 测试以及 Godot C# 编译已通过。Windows 可以使用临时 PostgreSQL 和签名 GNS 重跑首轮联测。

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/spatial-bridge/Release/astra_native.dll --client -- ./game ./game/native -run '^(TestPostgres(WorldCollectionClaimsHaveOneOwnerAndGeneration|PlayerSafeReturnPersistsDefeatedFormation|WorldBeaconsUseAuthoritativeVisitOrder|PersistentWorldScopesRoundTrip|PersonalWorldSharedDoorAndResourceRefresh|ProductionWorldLifecycles|OrdinaryGuardRefreshCommitsWithDrops)|TestExpeditionInheritedCooldownSurvivesCheckpoint)$' -v
```

## 主线和拾取验收

主线用例通过真实 GNS 席位进入访客世界，在访客离开前后分别尝试进入主线。完成剧情后核对来访开关，另一组 PostgreSQL 用例检查支线计数和延迟战果。拾取用例同时运行两个 Godot 进程，用数据库锁暂停奖励入账。正常视图的移动、待确认背包和结算后的材料使用都有断言。

```powershell
$env:ASTRA_TEST_GODOT_EXE = 'C:/public/Godot_v472/Godot_v4.7.2-stable_mono_win64_console.exe'
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/spatial-bridge/Release/astra_native.dll --client -- ./game ./game/native -run '^TestPostgres(QuestNodesAndDefeatsSurviveReentry|ProductionWorldLifecycles|GodotExpeditionPursuitAcrossOneRoomSeam)$' -v
```

本轮更新当前 v1 初始表。需要试玩新版本时，按预发布流程为它创建空 PostgreSQL 库并运行 `astra migrate`。[持久化数据规则](DATA.md)
