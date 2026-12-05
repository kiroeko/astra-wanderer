# 玩法模块与数据归属

Astra 的服务端按 17 个首发业务模块组织，家园作为后续模块保留现有实现。需求索引里的 21 篇专题仍分别记录玩家视角的规则。续玩与来访共用场景入口，世界与探索共用地图状态，复活由战斗、探索和场景各负责一段。[需求索引](../requirements/README.md) · [共用玩法规则](../requirements/COMMON_RULES.md)

## 模块索引

| 模块 | 服务端归属 | 写入和决策 |
| --- | --- | --- |
| 01 账号与会话 | [平台身份](../../server/platform/services/identity/) · [Astra 装配](../../server/cmd/astra/) | 账号、登录、会话接管由平台处理。开通 Astra 时在同一事务初始化角色、存档和教程。 |
| 02 场景、续玩与来访 | [scene](../../server/game/scene/) · [平台房间准入](../../server/platform/services/rooms/admission/) | 主世界登记、出发位置、续玩落点、最后使用的信标、跨场景回执和换设备后继续交接。来访等级、房主在线及当前会话由房间和玩法入口共同核对。 |
| 03 玩家资料卡 | [profile](../../server/game/profile/) | 头像、背景、称号、生日、展示柜、改名回执及运营修改。展示角色按角色装备读取成长信息，显示名仍写入平台账号。 |
| 04 好友 | [平台关系](../../server/platform/services/community/relationships/) · [游戏社交接线](../../server/game/player_social.go) | 好友申请、确认和解除复用平台。玩法用自己世界的来访策略决定好友是否可直入。 |
| 05 玩家与世界等级 | [progression](../../server/game/progression/) | 经验、突破阶梯、满级溢出、世界等级及调整冷却。奖励用例在原事务接入资产、区域解锁与成就。 |
| 06 角色养成 | [roles](../../server/game/roles/) · [养成命令](../../server/game/growth.go) | 模板和实例、角色等级与突破、技能、命座、重复获得转化及好感。装备共用的经验与找零算法由 [leveling](../../server/game/leveling/) 提供。 |
| 07 角色装备 | [equipment](../../server/game/equipment/) | 光锥、圣物、词条与套装、经验、精炼和实例校验。角色存档持有装备槽，库存和扣费由资产模块写入，三者在同一养成事务完成。 |
| 08 常用配队 | [formations](../../server/game/formations/) | 常用编队名单、启用选择、修订和永久保存。出战控制交给房间，秘境准备名单交给秘境。 |
| 09 实时战斗与角色生命 | [combat](../../server/game/combat/) · [native](../../server/game/native/) · [共享模拟](../../simulation/) | 动作、技能、命中、击倒和换人由房间权威推进。战斗负责已保存的角色生命值和团灭判定。 |
| 10 世界、地图与探索 | [exploration](../../server/game/exploration/) · [平台世界存储](../../server/platform/services/worlds/) | 地图定义、交互、机关、宝箱、采集世代、守卫刷新与冷却、素材掉落、Boss 奖励资格和领取。平台存储拥有世界修订和角色位置。 |
| 11 任务 | [quests](../../server/game/quests/) | 教程、主线和支线定义，进入条件、任务尝试与节点、击杀计数、任务道具、奖励回执，以及待房间应用的任务状态。专用任务秘境复用秘境挑战定义。 |
| 12 秘境 | [dungeons](../../server/game/dungeons/) | 活动开放、解锁、组队准备与锁定、资格、通关回执、兑换和限次。平台负责创建和回收房间，场景负责送玩家回程。 |
| 13 成就与通行证目标 | [objectives](../../server/game/objectives/) | 冻结目标定义、类型化事件和去重、计数、完成判定与成就领取回执。游戏奖励用例在原事务记下玩法事件。各目标按开放配置生效。 |
| 14 背包 | [backpack](../../server/game/backpack/) · [平台资产](../../server/platform/services/economy/assets/) | 游戏定义类别、目录、容量及会话写授权。平台资产统一写入库存、货币、奖励流水和溢出附件。 |
| 15 游戏内邮件 | [mail](../../server/game/mail/) · [平台资产](../../server/platform/services/economy/assets/) | 游戏邮件入口提供查阅、附件领取和删除，平台资产把整份附件领取与库存入账一起提交。 |
| 16 领奖体力 | [stamina](../../server/game/stamina/) | 自然恢复、恢复道具、余额和体力使用。秘境及世界 Boss 在各自兑换事务中扣体力并交付回执。 |
| 17 商城兑换 | [shop](../../server/game/shop/) | 商品目录、兑换资格与请求回执。扣款、整份交付和溢出邮件在同一事务。 |
| 18 家园（后续） | [home](../../server/game/home/) | 家园登记、家具放置和回收、家园好感装置冷却。来访仍走场景准入，角色好感由角色模块更新，开放由发布配置决定。 |

## 跨模块用例

- **进房、回程与续玩。** `scene` 统一保管落点和交接记录。任务、来访、秘境和阵亡入口各自决定是否发起交接，平台房间负责成员授权、会话和席位。目标房的权威角色样本负责确认入席。玩家刚进去就主动离开时，离席检查点也会确认已完成的来访，避免续玩重新返回已使用的票据。换设备先撤销旧会话，再把未完交接绑定给新会话。任务专用落点还会检查来源房和运动修订，防止离开旧房时覆盖已提交的落点。[场景存档](../../server/game/scene/bookmarks.go) · [抵达与接管](../../server/game/scene/arrival.go) · [立即离开回归](../../server/game/native/world_combat_windows_test.go)
- **复活。** 权威房间和战斗模块裁决倒地、团灭和生命值。探索定义安全信标、地图范围和机关遮挡。场景记录玩家在哪个世界最后解锁或使用信标，验证当前地图的落点，处理跨图复活和抵达。秘境保持自己的退场和奖励资格规则。[战斗生命](../../server/game/combat/vitals.go) · [信标选择](../../server/game/scene/beacons.go) · [复活要求](../requirements/REVIVAL.md)
- **地图机关和战果。** 探索按世界、地图和稳定内容键持有机关、冷却、掉落、Boss 资格以及关键遭遇的收据。关键遭遇收据、直接发奖、世界快照的完成记录一起提交。游戏应用层把同一权威事件交给任务、好感和成就，房间结果服务负责权威核对和有序提交。采集和宝箱奖励直接入背包，普通怪的地上素材仍通过服务端确认后入包。[地图状态](../../server/game/exploration/mechanism_store.go) · [遭遇结算](../../server/game/exploration/encounter_store.go) · [战果协调](../../server/game/expedition_settlement.go)
- **任务和秘境。** 任务维护自己的进度和奖项，秘境维护房间挑战结果与领奖资格。任务请求可使用秘境的通关条件，房间完成后交回任务继续结算。任务进度与状态发布记录共同入库，回执后的状态仍可供替换宿主补投。[任务进度](../../server/game/quests/progress.go) · [房间投影](../../server/game/quests/projection.go) · [秘境结果](../../server/game/dungeons/results.go)
- **发奖与兑换。** 各业务决定来源、可领取者、价格和幂等键。资产统一完成库存、钱包、账本和溢出邮件。应用层在同一事务内调用这些入口，确保任务推进、体力扣减、整个奖励和收据一起提交或一起回滚。[背包与邮件](INVENTORY.md) · [秘境兑换](../../server/game/dungeons/rewards.go) · [商城兑换](../../server/game/shop/shop.go)

`server/game` 主包保留 HTTP、房间授权、持久结果、账号导入和跨域事务的协调。模块公开自身类型和事务入口，调用方提供已获准的身份和已有事务。`player_saves` 是共享的事务锁点，场景维护续玩字段，等级模块维护经验及世界等级，任务维护投影修订。查询和账号导出可以跨模块读取同一事务快照。协议、数据库和回放使用现行 v1。[玩法服务接口](../../server/game/service.go) · [持久数据](DATA.md)

## 验证入口

Go 测试检查表写入归属和玩法依赖。在仓库根目录运行下列命令。后两条使用隔离的 PostgreSQL 和真实 GNS，覆盖完整玩法包、生产宿主及重点房间流程。

```powershell
go -C server test ./... -count=1
go -C server/platform test ./... -count=1
go -C server/examples test ./... -count=1
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/bridge/Release/astra_native.dll -- ./cmd/astra ./game -v
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/bridge/Release/astra_native.dll -- ./game/native -run '^TestPostgres(GameDeviceTakeoverSurvivesHostLoss|WorldVisitApprovalMovesAcrossHostsAndPreservesOrigin|WorldCombatLocksRankAndPartyPerEncounter|WorldBossReentryUsesOwnerAndNearbyAllies|DungeonReturnResumesWhenWorldReopens|DungeonPartyAdmissionAndReturn|DungeonRewardsUseCompletionRoster|DungeonStoryUnlockTrialAndQuota|VisitorRevivesAtPersonalBeaconAcrossMaps|SpatialAccidentAndTimedRevival|SpatialCampaignTravelFormationAndBeacon|SpatialDungeonEntryAndClear|ProductionWorldLifecycles)$' -v
```

核对重点用例实际报告 `PASS`。关键路径包括换设备和跨宿主来访、源世界重开后回程、跨地图复活、任务状态补投、秘境准备锁定和通关资格，以及采集竞争、Boss 兑换、商城回滚和邮件整份交付。[写入归属测试](../../server/platform/core/ownership_test.go) · [玩法依赖测试](../../server/game/dependency_test.go) · [验收脚本](../../server/scripts/test_postgresql.py)

### 本轮验收记录

- Windows x64 上，三个 Go 模块的常规测试、关闭 Go workspace 的平台测试和玩法 `go vet` 通过。生产宿主与玩法包在独立 PostgreSQL 17 上有 221 个用例及子用例报告 `PASS`。包括三种宿主角色启停、账号初始化、任务补投、装备、成就、商城和跨域事务。竞速服和真实 GNS 对战服分别从空库启动通过。
- 原生房间测试在独立 PostgreSQL 与真实 GNS 上运行，13 个选定用例及其子用例共 27 个 `PASS`。覆盖跨宿主来访、换设备接管、立即离席、回程、跨地图复活、房主和访客的世界等级结算，以及秘境、任务和家园流程。Godot 家园图形子用例显示 `SKIP`，计数只包含实际通过的用例。
- 普通怪掉落批量提交另跑了 1、8、16、32、64 房间，每组 4 轮，五组均通过。商城夹具在共享测试库内只更改自己的商品配置，并复验扣费后交付失败与回执写入失败的回滚。[掉落批量提交](../../server/game/guard_burst_postgres_test.go) · [商城和任务道具](../../server/game/shop_quest_items_postgres_test.go)
- 整仓扩展验收记录了 Go 的包级超时和几组既有夹具配置问题。重构起点 `1a58219` 同样复现跨区块追击配置中的 `null`、恢复夹具的来访资格，以及 Skyway 试玩夹具的检查点配置。平台维护与目录两项在整仓运行中有失败记录，单独复跑通过。本轮独立复验了立即离席后继续游玩，使用目标房权威样本完成来访回执后通过。
