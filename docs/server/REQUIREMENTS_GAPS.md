# 玩法需求与服务端实现差异

复审以 `0a922a6` 为基线，从现行的玩法需求核对服务端入口、房间权限、持久化和结算。最新复审和规则归纳列在前面，随后保留 `2c23947` 基线的 15 项差异及其修复证据。首发和后续开放条件沿用各模块的需求。[玩法需求索引](../requirements/README.md) · [共用玩法规则](../requirements/COMMON_RULES.md) · [原清单验收记录](REVIEW_ACCEPTANCE.md)

## 第二轮复审

### 16 取得秘境回程或来访票后，入场前换设备会丢失交接

**已用真实 PostgreSQL、GNS 和实际 HTTP 入口复现两条路径。** 访客在好友世界进入单人秘境，正常离场取得回好友世界的票。房主仍在游戏内，访客还没有用票入场便确认换设备。新会话调用接管入口和重试原离场均返回 HTTP 404，「开始游戏」回到自己的世界。另一次在申请获批并拿到入场票后、实际进好友世界前换设备，接管入口和「当前来访」也都返回 404。已有挑战中换设备、回程票尚未签发两项回归，这次覆盖签发后到实际入场之间的窗口。[设备接管规则](../requirements/ACCOUNTS.md#双设备接管) · [秘境回程规则](../requirements/COMMON_RULES.md#目标世界和落点) · [回程会话绑定与完成时间](../../server/game/dungeon_returns.go#L43) · [实时接管条件](../../server/platform/core/netcode/room_device_handoff.go#L16)

回程写入 `completed_at` 的时机是目标房签发入场票。设备接管只接续还未写入该时间的回程。目标房可能已有预留席位，但实时接管要求本人已经入场。来访同样在签发入场票后停止重新绑定会话，且此时还没有记录玩家抵达。[回程票签发](../../server/game/dungeon_returns.go#L113) · [来访票签发与接续](../../server/game/world_visit_moves.go#L223) · [设备接管选席](../../server/platform/services/rooms/directory/device_handoff.go#L15)

验收覆盖来源已离场、目标已签发票据、本人已入场三个阶段。在每个阶段确认第二台设备接管。新会话用当前权限接续同一次交接，保留原回程与有效的个人落点，旧会话无法继续使用原票，全程至多一个有效席位。来访权限在交接中失效时，使用该次交接规定的回退位置。[原回程回归](../../server/game/native/dungeon_lifecycle_windows_test.go) · [原来访回归](../../server/game/native/world_visit_moves_windows_test.go)

### 17 满级经验折算绕过整份直发规则

**已用 PostgreSQL 分别复现任务交付和宝箱开启。** 玩家已达 60 级，同时获得经验和一件材料，材料对应的堆叠已达 999。两条路径都将经验折成 25 单位货币直接进余额，只发一封材料邮件。本次奖励应在折算后合并判断容量，装不下时按附件期限分封。[满级经验折算](../requirements/PROGRESSION.md#玩家等级与经验) · [整份直发约定](../requirements/INVENTORY.md#物品发放与现场获取) · [经验折算](../../server/game/player_world_level.go#L233) · [任务交付](../../server/game/quest_http.go#L465) · [宝箱结算](../../server/game/exploration_collections.go#L290)

验收覆盖正好满级、跨过满级和已满级。先完成经验及重复角色折算，再决定整份道具和货币入包或按期限分封。进度、领取资格与回执随奖励在同一事务确认。失败回滚、同键重试和领附件时分别核对余额、堆叠和门槛进度。[既有重复角色回归](../../server/game/quest_rules_postgres_test.go#L121) · [附件回归](../../server/game/inventory_postgres_test.go)

### 18 同一世界的机关共用一个存档上限

**已用 `check-config` 复现。** 在拓宽的样例主地图中，将新增机关分散到不同区块。增加 256 个时校验通过，增加 2,200 个时报告 `exceeds the 16384-byte object save budget`，服务启动前即被拒绝。加载器把主地图及其附属地图的机关键合计进一份世界存档预算。同步已经按区域索引，存档仍按整世界估算。这会在扩充地图内容时阻止部署。[世界持久化规则](../requirements/WORLDS.md#持久与临时世界) · [区块索引与存档预算](../../server/game/exploration/world_objects.go#L126) · [物件保存格式](../../server/game/exploration/world_objects.go#L203) · [启动校验](../../server/game/exploration/layout.go#L507)

验收以至少 3,000 个分布在多张地图和多个区域的机关为例，核对启动、跨区激活、重开后的原状态以及重复操作的唯一奖励。持久状态可以按世界、地图、机关键或所属分区写入。每个区域的同步容量、访问范围及存档修订继续独立校验。这里的 3,000 是容量回归样例，具体地图的密度由场景配置决定。[世界变更事务](../../server/game/world_objects.go) · [三维驻留与投影](../network/WORLD_RESIDENCY.md)

### 19 技能成长配置与房间可用动作没有对齐

**已用当前发布配置及 `check-config` 复现。** 使用现有普攻和两种远程技能的结构可以通过。将普通攻击配置为远程动作后，模板校验拒绝，原因是普攻硬绑定近战动作。保持现有普攻，再为角色启用第三个已有的远程动作，场景校验以每角色最多两个远程动作拒绝。反过来，把主动技能的动作号设成该角色可入场地图里均没有定义的 `250`，配置通过。开场后的动作注册只取地图已定义的近战和投射物动作，技能可出现在成长面板上却没有可执行的战斗效果。[三条技能线](../requirements/CHARACTERS.md#探索技能和战斗技能) · [技能模板及地图校验](../../server/game/growth_skills.go#L32) · [普攻绑定](../../server/game/growth_skills.go#L85) · [远程数量与预算](../../server/game/exploration/ranged_skills.go#L40) · [三维房间动作注册](../../server/game/native/spatial_expedition.go#L124)

验收先把普攻、主动技能和大招定义成角色的三个位置，每个位置明确绑定可执行的技能效果与成长。开服校验可入场角色的三招在对应场景都有定义，缺失时指出角色、技能与地图。用全远程和混合角色跑真实房间，核对三个输入都能释放、单独冷却并应用各自成长。容量按配置允许的最大同时在空数量和消息成本校验，继续覆盖短冷却、多人同时出招和跨区飞行。[投射物并发预估](../../server/game/exploration/ranged_skills.go#L130) · [现有投射物回归](../../server/game/native/expedition_projectiles_test.go)

### 发行配置与验收

当前发布模板仍开放 `expedition`、`forest-chamber` 和 `forest-trial`，三者使用平面场景。已用发布模板实际登入并进入主地图、附属地图及秘境。三维玩法另有真实房间联测。发行时需用三维首发地图及对应秘境替换模板内容，并在八人真客户端和目标网络上验收同图跨区、战斗、重连及结算。[首发需求](../requirements/README.md) · [发布模板](../../server/configs/config.launch.json#L10) · [场景目录](../../server/game/exploration/layouts.json) · [模板联测](../../server/game/native/launch_config_windows_test.go) · [发行验收](FIRST_RELEASE.md#发行验收)

### 模块复验记录

服务端及平台的 `go test ./...` 通过。用隔离的 PostgreSQL 19 空库执行 `go -C server test -count=1 -json ./game`，79 项通过，零跳过，掉落并发批次跑 8 轮。平台另跑 14 项真实 PostgreSQL 用例，包括自助与运营删号、清理遇到活跃房间、资料写入、好友解除后的来访撤权及资产回滚。原生组实际通过 25 项顶层用例，其中 18 项使用 PostgreSQL 和 GNS，7 项覆盖共享战斗模拟和投射物。前述第 16—19 项由另外的隔离复现确认。[PostgreSQL 验收入口](../../server/scripts/test_postgresql.py) · [GNS 测试目录](../../server/game/native/)

| 模块 | 本轮覆盖的正常流程和边界 | 代表性回归 |
| --- | --- | --- |
| [账号](../requirements/ACCOUNTS.md)、[存档](../requirements/PLAYER_SAVE.md)、[资料卡](../requirements/PLAYER_PROFILE.md)、[好友](../requirements/FRIENDS.md) | 运营开通、初始化唯一存档与主角、原席换设备、强停后续接、资料展示及改名、好友权限撤销、删号冷却与跨宿主清理。入场票已签发但本人未抵达的交接见 16。 | `TestPostgresTrialAccountAccess`、`TestPostgresGameDeviceTakeoverSurvivesHostLoss`、`TestPostgresPublicPlayerProfileAndRenamePolicy`、`TestPostgresFriendAccessAndPlayPresence`、`TestPostgresSelfDeletionCooldownAndCancellation` |
| [玩家与世界等级](../requirements/PROGRESSION.md)、[角色](../requirements/CHARACTERS.md)、[装备](../requirements/EQUIPMENT.md)、[编队](../requirements/FORMATIONS.md) | 玩家等级突破、世界档位和参战人数锁定、角色成长和重复获取、技能条件和好感、穿戴中装备的养成消耗、角色配装共享与八套编队。满级经验进入奖励时见 17。 | `TestPostgresWorldLevelUnlockAndAdjustment`、`TestPostgresWorldCombatLocksRankAndPartyPerEncounter`、`TestPostgresCharacterAffinityUsesKillRosterAndSurvivesArchive`、`TestPostgresCharacterSkillsSpendConfirmedMaterialsAndAffectOnlyTheirAction`、`TestPostgresCharacterEquipmentIsSharedByFormations`、`TestPostgresSavedFormationLimit` |
| [实时战斗](../requirements/COMBAT.md)、[阵亡与复活](../requirements/REVIVAL.md) | 权威蓄力档位和冷却、受击中断、事故落点与 20% 生命值、访客的个人信标和跨图落点、新手教程全灭后重进。技能绑定的配置边界见 19。 | `TestSpatialHoldTiersUseReleasePoseAndSharedCooldown`、`TestSpatialChargeInterruptionAndResistance`、`TestPostgresSpatialAccidentAndTimedRevival`、`TestPostgresVisitorRevivesAtPersonalBeaconAcrossMaps`、`TestPostgresTutorialReentryRevivesAtHiddenStart` |
| [世界](../requirements/WORLDS.md)、[来访](../requirements/WORLD_VISITS.md)、[世界奖励](../requirements/EXPLORATION_REWARDS.md)、[家园](../requirements/HOME.md) | 主附地图、好友直入、批准来访、房主短断和离开、恢复各自安全点、机关交互与房主奖励、采集、掉落过期与防重领、Boss 资格及兑换。家园用启用配置核对访问、布置及家具赠送。机关大地图容量见 18。 | `TestPostgresWorldVisitApprovalMovesAcrossHostsAndPreservesOrigin`、`TestPostgresRecoverVisitedWorldUsesEachPlayersSafePoint`、`TestPostgresProductionWorldLifecycles`、`TestPostgresGroundDropsReopenWithWorldAndMap`、`TestPostgresWorldBossLocksRosterAndRedeemsAtomically` |
| [任务](../requirements/QUESTS.md)、[秘境](../requirements/DUNGEONS.md)、[成就与通行证目标](../requirements/OBJECTIVES.md) | 限制区、主线重开和支线对话续接、任务投影补投、活动截止时有效票、单人和组队、取消准备、通关资格、试用角色、回程及领奖额度。成就和计数器覆盖来源、重复投递及领取回滚。 | `TestPostgresQuestMainExplicitRestart`、`TestPostgresQuestRoomProjectionRecoversAfterInterruptedDelivery`、`TestPostgresSpatialDungeonEntryAndClear`、`TestPostgresDungeonPartyAdmissionAndReturn`、`TestPostgresDungeonStoryUnlockTrialAndQuota`、`TestPostgresDungeonRewardsUseCompletionRoster`、`TestPostgresAchievementClaimsAreAtomicAndReplayable`、`TestPostgresStableDefeatAndPassiveObjectives` |
| [背包](../requirements/INVENTORY.md)、[邮件](../requirements/MAIL.md)、[体力](../requirements/STAMINA.md)、[商城](../requirements/SHOP.md) | 背包容量和唯一物品、整封领取和期限分封、无法领取的附件校验、体力按时间恢复与消费幂等、商城扣款和发奖同进退。 | `TestPostgresSharedBackpackAndMail`、`TestStaminaRegenerationUsesElapsedTimeAndPhaseBoundaries`、`TestPostgresStaminaRestorationOnlyConsumesOnce`、`TestPostgresShopUsesExactBalanceAndAtomicReceipt` |

另构建当前托管网络测试程序，尝试三项旧联测。跨区追击的启动夹具写了当前配置读取器拒绝的 `null`，在临时夹具中省略空字段后又触发 19 的每角色远程动作上限。八人接管和双人共享机关夹具都在房主实际进场前申请来访，触发 `world_visits_closed`。三项均未执行到玩法断言。家园的可选 Godot 子用例未运行。[追击夹具](../../server/game/native/expedition_seam_windows_test.go#L121) · [八人联测程序](../../client/network/Astra.Network.Tests/PersonalWorldRecoveryChecks.cs#L35) · [双人机关联测程序](../../client/network/Astra.Network.Tests/PersonalPuzzleChecks.cs#L25) · [待确认的规则](#待确认的规则)

## 第二轮修复与验收

状态归属、阶段与权限、关键事件及完整结算已合并到现行共用玩法规则。来访档位以对象、审批方式和房主条件表达。回程与发奖分别以共用的落点表及结算规则为准。[共用玩法规则](../requirements/COMMON_RULES.md) · [来访档位](../requirements/WORLD_VISITS.md)

| 编号 | 已修正的行为 | 回归证据 |
| --- | --- | --- |
| 16 | 已入场席位轮换恢复凭据，未入场的预留席位轮换入场票。来访和秘境回程的目标房单独记录，实际抵达后才完成交接。新会话沿用原目的地和有效落点。 | `TestDeviceHandoffRotatesAnUnusedTicket` 检查旧票失效、期限及入场数据保留。真实 GNS 用例覆盖已签票的秘境回程和已批准的来访在换设备后入原目标房，以及源房关闭后的回程补办。 [预留票回归](../../server/platform/core/netcode/reconnect_retention_test.go) · [秘境](../../server/game/native/dungeon_lifecycle_windows_test.go) · [来访](../../server/game/native/world_visit_moves_windows_test.go) |
| 17 | 任务及宝箱把满级经验产生的货币纳入该次奖励，先同币合并，再按整份判容量。进度、扣费、发放和领取回执保持原子提交。 | `TestPostgresPlayerExperienceSharesDirectReward` 覆盖已满级、跨过满级和正好满级，核对币种合并、附件期限、余额和重复领取。 [经验及直发回归](../../server/game/player_world_level_postgres_test.go) |
| 18 | 机关按世界、地图和物件保存，机关状态、修订及交互回执在同一事务写入。房间加载自己地图的紧凑投影，仍按区域同步。账号档案和任务世界保存机关状态及激活时间。 | `check-config` 和真实房间都接受新增的 3,200 个分散机关。双宿主联测强停原宿主后，访客和房主按各自落点重进，3,200 个冷区状态仍存在，重复请求保留原机关奖励。PostgreSQL 回归另核对附图同名键、修订隔离及重复激活。 [容量回归](../../server/game/world_object_store_postgres_test.go) · [来访恢复](../../server/game/native/world_visit_moves_windows_test.go) · [同步回归](../../server/game/native/expedition_world_objects_udp_test.go) |
| 19 | 三条技能成长线均可绑定远程动作。启动时检查场景效果。容量按可选角色和试用角色的实际技能配置计算，并在入场和恢复时守住该上界。 | `check-config` 接受全远程角色，拒绝缺失的动作并报出地图与角色。`TestSpatialFighterCastsAllThreeRangedSkillsWithSeparateCooldowns` 检查各自伤害、冷却和同拍释放。原有 96 席启动配置与八席投射物检查点回归通过。 [启动检查](../../server/cmd/astra/gameplay_test.go) · [战斗模拟](../../server/game/native/spatial_campaign_test.go) |

服务端与平台的 `go test -count=1 ./...` 通过。独立的 PostgreSQL 19 空库运行 `go -C server test -count=1 -json ./game`，81 项顶层用例实际通过，零跳过。另通过 9 项 PostgreSQL＋GNS 及 8 项原生战斗、检查点和区域同步用例。C# 网络 SDK 构建和自测通过，接管会根据宿主返回的信息使用新票或原席的替换凭据。数据库使用更新后的 v1 初始化。[平台验收入口](../../server/scripts/test_postgresql.py) · [GNS 联测目录](../../server/game/native/) · [客户端接管](../../client/network/Astra.Network/BackendClient.DeviceLogin.cs)

## 修复与验收记录

| 编号 | 已修正的行为 | 回归证据 |
| --- | --- | --- |
| 01 | 好友直入和批准申请都要求房主实际在游戏内。短断时原席仍有效，原席过期后大厅心跳无法让访客继续留在该世界。 | `TestPostgresWorldVisitApprovalMovesAcrossHostsAndPreservesOrigin` 用真实 GNS 验证大厅拒绝、入场后批准、原席重连、过期清退和原点回程。 [来访联测](../../server/game/native/world_visit_moves_windows_test.go) |
| 02 | 宿主故障后，原来访资格仍有效时，房主和访客按各自在该世界的可用安全点恢复。旧宿主或旧房被清理时保留已入场房主的恢复期限，访客可先于房主重新连入。安全点失效时使用可用信标。 | `TestPostgresRecoverVisitedWorldUsesEachPlayersSafePoint` 强停旧宿主，双方先取票、访客先入场，落在同一世界的不同坐标。`TestPostgresWorldSafetyFollowsEachVisitorAndBossExit` 验证附属地图的安全点和失效信标回退。 [恢复联测](../../server/game/native/world_visit_moves_windows_test.go) · [安全点回归](../../server/game/player_progression_postgres_test.go) |
| 03 | 设备接管在换会话的事务内重新绑定秘境来源和待完成回程。符合来访条件时回实际出发的世界，来访资格失效时回自己的安全点。 | `TestPostgresSoloAndPublicDungeonReturnUseTheDepartedWorld` 验证挑战中接管、原 Actor ID、旧会话拒绝和公开匹配回退。`TestPostgresDungeonReturnResumesWhenWorldReopens` 验证回程已提交但暂时无法入场时换设备并重开宿主。 [秘境生命周期联测](../../server/game/native/dungeon_lifecycle_windows_test.go) |
| 04 | 每个机关独立配置交互资格和经验受领者。在权威房间与存档事务内核对授权，世界修订、回执和奖励一同提交。 | `TestPostgresRecoverVisitedWorldUsesEachPlayersSafePoint` 验证访客可交互的机关、仅编辑者可用的机关、奖励只给房主和重开后重试。`TestPostgresGameplayReceiptsRollBackAndReplay` 核对回滚。 [机关联测](../../server/game/native/world_visit_moves_windows_test.go) · [回执回归](../../server/game/action_receipts_postgres_test.go) |
| 05 | 大世界 Boss 允许免费、体力、道具、货币或组合兑换。扣费、发奖及领取资格在同一事务内结算。 | `TestPostgresWorldBossLocksRosterAndRedeemsAtomically` 覆盖三种配置、扣费失败回滚、获奖资格、重开、过期和原回执重放。 [Boss 兑换回归](../../server/game/world_boss_rewards_postgres_test.go) |
| 06 | 有活动范围的共享世界任务可从实际所在房间接取并立即进入。使用该席位的权威地图与坐标判定，接取、参与和房间活动限制同事务登记。 | `TestPostgresRecoverVisitedWorldUsesEachPlayersSafePoint` 覆盖大厅拒绝、范围外拒绝且无记录、范围内接取即参与。`TestPostgresBoundedWorldQuestKeepsARevivalDestination` 检查写入的活动边界。 [任务联测](../../server/game/native/world_visit_moves_windows_test.go) · [任务事务回归](../../server/game/quest_rules_postgres_test.go) |
| 07 | 受限任务在加载配置时校验可用信标。角色团灭后，主动复活和重新登入统一选择任务场景的信标。 | GNS 联测让访客被守卫击败，确认满血回到任务信标并保持节点。另一位玩家从保存的团灭状态走「开始游戏」并恢复同一任务。PostgreSQL 用例验证即使最近的普通信标在另一张地图，重登也选任务地图。 [任务复活联测](../../server/game/native/world_visit_moves_windows_test.go) · [信标回归](../../server/game/quest_rules_postgres_test.go) |
| 08 | 任务奖励包含重复角色时，先计算转换结果，再合并道具与货币。整份直发，装不下时按期限分封。 | `TestPostgresQuestCharacterConversionDeliversOneReward` 验证第 2 至第 8 次在容量不足时的结果、分封和重放。 [任务奖励回归](../../server/game/quest_rules_postgres_test.go) |
| 09 | Astra 仅挂载账号初始化与受控获取。平台仍可按应用配置挂载通用创角。 | `TestPostgresTrialAccountAccess` 验证运营开通后仅有一名主角，玩家用已登录会话调用通用创角返回 HTTP 405。 [账号回归](../../server/game/player_save_postgres_test.go) |
| 10 | 目录拒绝把唯一物品等不可累积的道具配为命座材料或抽取返还。 | `TestAcquisitionInventoryRequiresRepeatableRewards` 核对无效配置诊断。`TestPostgresCharacterCopiesGrantMaterialsThenOverflow` 验证第 2 至第 9 次、失败回滚、并发同键和账本。 [配置回归](../../server/game/template_test.go) · [成长回归](../../server/game/growth_postgres_test.go) |
| 11 | 发奖和运营邮件都检查每封附件能否装进空背包。商城拒绝不可领取的配置，在交易中再次检查，失败时保留余额。 | `TestPostgresShopUsesExactBalanceAndAtomicReceipt` 和 `TestPostgresSharedBackpackAndMail` 检查 999 与 1,000、暂时满仓、出错回滚、币种溢出、运营邮件和整封领取。 [商城回归](../../server/game/shop_quest_items_postgres_test.go) · [背包和邮件回归](../../server/game/inventory_postgres_test.go) |
| 12 | 养成找零尊重每种材料的堆叠上限，返回能交付的最大经验值，余数向下舍。 | `TestExperienceChangeFitsTheMaterialStacks` 复验 25、101 面额和 100,829 经验，穷举小组合对照最大值。真实 PostgreSQL 跑角色、光锥和圣物养成回归。 [找零回归](../../server/game/leveling/levels_test.go) · [成长回归](../../server/game/growth_postgres_test.go) |
| 13 | 权威拾取结果带着当时的进度一并持久化。原掉落重试读原结果。 | `TestPostgresGroundDropsReopenWithWorldAndMap` 用新房间重新打开原地图。玩家进度随后改变，重复拾取仍返回原进度且背包只增加一次。 [掉落回归](../../server/game/exploration_loot_instance_postgres_test.go) |
| 14 | 同一次击杀按受领者合并其直接奖励，关键遭遇完成回执和整份发奖继续共用事务。 | `TestPostgresDirectGuardRewardsGroupByKill` 验证两名受领者各自发放，同 tick 两次击杀分别结算。`TestPostgresCriticalEncounterCompletionAndDirectRewards` 检查失败回滚、关键遭遇重放和账本对账。 [击杀结算回归](../../server/game/expedition_encounters_postgres_test.go) |
| 15 | Compose 初始化取明确的首发模式清单，发布包携带同一配置。当前首发模板开放 `expedition`、`forest-chamber`、`forest-trial`。 | `TestPostgresLaunchConfigurationExposesItsWorldAndDungeon` 用仓库首发配置启服后实际登录、进入主地图、附属地图与秘境，关闭的活动和家园直接取票也被拒绝。另复验 Compose 初始化和 `check-config`。 [首发配置](../../server/configs/config.launch.json) · [生产入口联测](../../server/game/native/launch_config_windows_test.go) |

服务端修复提交为 `3a68472`。在 Windows amd64 上执行了 `go -C server test ./...` 和 `go -C server/platform test ./...`。使用隔离的 PostgreSQL 19 空库运行 `go -C server test -count=1 ./game`，79 项通过，掉落并发批次用 `ASTRA_TEST_DROP_BURST_ROUNDS=8` 实际执行。平台的账号删除、撤权、跨宿主操作转发、席位交接及运营发奖回滚共 8 项 PostgreSQL 用例通过。使用 GNS 和 C++ 原生库另跑 7 项联机用例与 1 项活动区和血量检查点用例，均实际通过。 [平台验收入口](../../server/scripts/test_postgresql.py) · [GNS 测试目录](../../server/game/native/)

`check-config` 与 Compose 初始化通过。用 `server/scripts/package_deploy.py --package server --arch amd64 --arch arm64` 从修复提交生成发布包，核对每份包内的首发白名单和 Compose 架构。当前 v1 更新了拾取回执、关键遭遇发奖和来访回执表，本轮以新建空库复验。 [数据库初始化](DATA.md) · [部署入口](DOCKER.md)

## 审查时确认的差异

### 01 房主停在大厅时仍能接待新访客

房主实际在游戏内时，好友可以直入，允许申请的来访可以在批准后进入。已在场访客可以等房主短线续接。**已用 PostgreSQL 和 GNS 复现好友直入。** 房主停在大厅发心跳，好友列表显示离线，房主没有任何房间席位，访客仍成功取得票据并入场。审批接线也使用可由大厅续期的在线记录。已有访客的离场检查另有原席判断，原席过期后仅剩大厅心跳的情形需要单独验证。[来访规则](../requirements/WORLD_VISITS.md) · [好友在线状态](../requirements/FRIENDS.md) · [来访的在线检查](../../server/platform/services/rooms/admission/visit_presence.go) · [审批接线](../../server/platform/backend/personal_world_visits.go)

验收时分别走好友直入与申请审批。房主在大厅时访客留在来源地图，房主实际入场后才能加入。房主短断时已在场访客能继续，原席恢复期限届满后仅有大厅心跳也要结束来访，访客用原出发点回程。

### 02 宿主故障后，访客重进使用了地图起点

访客仍有权回到原来访世界时，应优先用自己在该世界记录的安全点。**已用真实 PostgreSQL 和双宿主 GNS 复现。** 访客保存的安全点 X 为 `500`。强停原宿主后，房主和访客从故障重进接口回到同一个世界，访客的权威坐标 X/Z 是地图入场点 `(-700, 900)`。恢复取票没有携带访客安全点，恢复位置的后续查询按入场玩家自己的世界查找。[安全点](../requirements/PLAYER_SAVE.md#安全点) · [来访续接](../requirements/WORLD_VISITS.md#离场与续接) · [故障恢复取票](../../server/platform/backend/personal_world_http.go) · [落点选择](../../server/game/player_resume.go)

验收时让房主和访客分别保存不同的安全点并终止宿主。由另一宿主恢复后，二人回到同一个世界、各自有效的地图和坐标。另测访客安全点失效时的信标回退，以及来访资格已撤销时按最初出发点回自己世界。普通「开始游戏」的安全落点已有独立验收记录。[原验收](REVIEW_ACCEPTANCE.md#玩家存档与续玩)

### 03 换设备接回秘境后，离场丢失来访回程

正常离开普通秘境，要回实际入场前所在的主世界，并使用本人当时的安全点。**已用 PostgreSQL 和 GNS 复现。** 访客在好友世界进入单人秘境，第二台设备确认接管会话后取得同一秘境、同一 Actor ID，原房主持续在线。用新会话正常退出秘境却返回自己的世界。会话接管会重新绑定实时席位，秘境的入场来源仍按旧会话保存，后续按新会话查询失败后使用自有世界的回退。[秘境回程](../requirements/COMMON_RULES.md#目标世界和落点) · [会话接管规则](../requirements/ACCOUNTS.md) · [席位重新绑定](../../server/platform/services/rooms/directory/device_handoff.go#L35) · [入场来源](../../server/game/dungeon_world_departure.go#L24) · [正常离场](../../server/game/dungeon_returns.go#L45)

验收时在挑战中及已生成回程任务后各接管一次设备。原来访仍有效时，按入场来源返回并保留原来访记录。原房主离开或撤销权限时，才回自己世界的安全点。旧会话不能继续领取或退场。

### 04 机关无法分别配置交互者和奖励受领者

世界物件的交互资格与奖励受领者可以独立配置。**已用 PostgreSQL 和 GNS 复现。** 房主和访客到同一机关附近，访客的激活请求返回 HTTP 403，房主激活成功并得到新的世界修订。通用机关先检查世界级编辑权限，机关配置没有物件级的交互和受领规则，经验发给操作者。宝箱和采集点已有各自专门的归属规则。[世界规则](../requirements/WORLDS.md#持久与临时世界) · [采集与宝箱](../requirements/EXPLORATION_REWARDS.md#采集与宝箱) · [机关配置](../../server/game/exploration/world_objects.go) · [激活与发奖](../../server/game/world_objects.go#L53)

验收时在同一张地图配置两个不同权限的机关。普通访客只能触发许可的那个，按配置给房主发奖一次。撤销权限与交互交错时核对同一事务的判定，重复请求和地图重开后核对奖励与状态。

### 05 大世界 Boss 兑换只支持消耗体力

大世界 Boss 奖励点可免费领取，也可消耗指定资源，体力是其中一种。**源码确认。** `BossRewardRule` 只有 `StaminaCost` 和发放物品，领奖事务也只扣体力。已有普通秘境的兑换实现能扣其他资产，世界 Boss 入口还没有相应配置和结算。[Boss 领奖规则](../requirements/EXPLORATION_REWARDS.md#大世界-boss-领奖) · [Boss 奖励配置](../../server/game/exploration/world_loot.go#L54) · [Boss 兑换事务](../../server/game/world_boss_rewards.go#L154) · [秘境兑奖](../../server/game/dungeon_rewards.go)

验收时分别配置免费、体力和指定道具或货币的奖励。资源不足时，原资源和领取资格都保留。扣费、发奖和资格同事务成功，同一请求重试不给第二份。

### 06 带活动区的接取即进入任务可以通过配置却无法接取

任务的参与规则可以配置为接取即进入，活动区由任务配置决定。**已在 PostgreSQL 上调用接取处理器复现。** 共享主世界中的支线配置 `on_accept` 和活动区，目录校验通过。接取时，处理器遇到没有专用地图的受限任务就拒绝进入，因此玩家也无法接取。[任务进入和活动区](../requirements/QUESTS.md#任务与参与) · [进入条件校验](../../server/game/quests/entry.go#L49) · [接取处理器](../../server/game/quest_http.go#L145)

验收时在目标主世界用实际接取入口触发参与，检查入场资格、状态投影和活动区限制。条件不满足时，拒绝后不留下半个任务状态。若某类组合在规则中明确闭合，启动校验应直接指出冲突的任务和字段。

### 07 共享主世界的受限任务可以让阵亡玩家失去复活点

任务场景必须有入场可用的信标。**已在 PostgreSQL 任务进入事务和复活落点求解中复现。** 配置成功的主世界地图支线设置活动区，玩家已写入参与状态。全队阵亡后，复活求解认定任务要用本地信标，目录却只对有专用地图的任务保证自动信标。该地图没有符合条件的信标，求解返回找不到落点。[任务场景信标](../requirements/COMMON_RULES.md#安全点和重生信标) · [任务目录校验](../../server/game/quests.go#L265) · [阵亡落点](../../server/game/player_revival.go#L214)

验收时配置同类任务，测试目录能保证可用的任务信标或明确适用的合法回退。再用真实房间触发团灭，验证主动复活和掉线重登都能回到正确场景，活动限制和任务进度继续生效。

### 08 重复角色转换把同一次任务奖励拆成入包与邮件

直接奖励以完整的一份决定入包或按附件期限分封。**已在 PostgreSQL 任务奖励事务中复现。** 材料格已满时，任务通常奖励的已有材料仍可堆叠，但重复角色转化的命座材料需要一个新格。当前普通材料直接到账，命座材料单独发邮件。两笔写入随任务一起提交，容量判断各自完成。[整份直接发放](../requirements/INVENTORY.md#物品发放与现场获取) · [重复角色规则](../requirements/CHARACTERS.md#重复获得) · [任务发奖顺序](../../server/game/quest_rewards.go#L44) · [重复获取发奖](../../server/game/growth_acquisition.go#L37)

验收时先确定角色发放或重复转换的最终内容，再合并任务所产生的物品及货币判断容量。复测第 2 至第 7 次，以及第 8 次以后的材料和积分。礼包够放时一起到账，否则整份进入邮件并按期限分封，重复提交和事务回滚都只使用一次任务及角色获取次数。

### 09 通用角色创建入口绕开了 Astra 的角色获得规则

注册初始化一名起始角色。同模板后续获取按命座和超额返还规则处理。**源码确认。** Astra 仍装配平台的普通创角操作。该操作对无额外获取条件的模板开放，数据库只约束账号下的角色名和数量，没有以 Astra 的同模板角色获取规则限制这条路径。[起始档案](../requirements/ACCOUNTS.md) · [重复角色规则](../requirements/CHARACTERS.md#重复获得) · [通用操作装配](../../server/platform/backend/operations_builtin.go#L29) · [角色写入](../../server/platform/services/identity/characters/repository.go#L70)

验收时确认 Astra 仅通过账号初始化和授权的角色获得用例写入角色。正常账号初始化至登入只有一名起始角色，既有角色的重复获得按次数返回材料和积分。平台的创角选项仍由使用该模块的游戏自行选择。

### 10 唯一物品可被配置成重复获得的命座材料或抽取返还

角色第 2 至第 7 次获得，应每次给一份命座材料。第 8 次起，应每次返还一份抽取道具并给积分。**源码确认。** 角色模板的关联校验检查奖励键是否冲突，未限制这些周期性奖励的背包类型。若奖励定义为唯一重要物品，第二份会按背包规则静默跳过，获取次数仍推进。[重复获得](../requirements/CHARACTERS.md#重复获得) · [唯一物品规则](../requirements/INVENTORY.md#重要物品) · [模板校验](../../server/game/roles/templates.go#L127) · [重复次数与发奖](../../server/game/growth_acquisition.go#L37) · [唯一物品去重](../../server/platform/services/economy/assets/delivery.go#L132)

验收时用一份唯一物品的错误配置检查启动拒绝及诊断。再用可累积的材料和抽取道具，从第 2 次至第 9 次连续验证实际到账、邮件溢出、积分及重试。

### 11 商城可扣费后寄出空背包也领不了的邮件

一种材料或食物只能占一格，每格最多 999。容量不足可整份寄送，邮件附件整封领取。**已用真实 HTTP 和 PostgreSQL 复现。** 商城配置送出 1,000 份同种材料，购买后余额已扣，邮件已生成。背包为空也不能领，未领取附件的邮件不能主动删除。共享的奖励和邮件层会接收这种数量，因此配置过大的运营附件或其他直发奖励也需检查。[背包容量](../requirements/INVENTORY.md#分类与格数) · [邮件领取](../requirements/MAIL.md#领取与删除) · [商城兑换](../requirements/SHOP.md) · [奖励校验与容量规划](../../server/platform/services/economy/assets/delivery.go#L113) · [附件领取](../../server/platform/services/economy/assets/mail.go#L145)

验收时对各发奖入口检查理论可领取量，确保这类商城兑换不会扣费成功后交付不可领取的附件。复测 999、1,000、暂时没有空格、同类附件合并、运营发送和币种余额溢出，保留整份判断和原领取限制。

### 12 养成经验可以算出本来能避免的超限找零

升级结算要按允许的经验材料面额找零，余数向下舍去。**Go 计算用例已复现。** 面额为 25 和 101，找回 100,829 经验时，当前函数给 4,017 个小面额和 4 个大面额。用 78 个小面额与 979 个大面额可给出同等经验，且每种都在 999 内。当前找零只对能整除最小面额的较大面额做进一步兑换。多出的同种材料进入上述不可领取的附件路径，完整养成结算仍需复验。[升级经验与找零](../requirements/CHARACTERS.md#升级经验结算) · [背包容量](../requirements/INVENTORY.md#分类与格数) · [共享找零函数](../../server/game/leveling/levels.go#L162)

验收时覆盖角色、光锥和圣物升级。可精确找零且不超限时，应返回可交付的面额组合。只能向下舍时，核对合法组合的经验总值和收据，并用真实养成操作验证金币、素材、等级及背包容量一同结算。

### 13 重试已成功的拾取会返回新的角色进度

同一次成功的拾取需要沿用原结果。**已在 PostgreSQL 拾取事务复现。** 首次拾取时返回的角色进度为 1 级。保存 2 级后，用同一个掉落标识再拾取，返回的道具和数量相同，但进度变成 2 级。背包实收一件。拾取先从当前角色数据组装回执，再检查掉落是否已经领取。[拾取回执](../requirements/INVENTORY.md#物品发放与现场获取) · [拾取事务](../../server/game/exploration_loot.go#L277)

验收时在角色进度发生变化及地图迁宿主后重试，已领取的掉落返回原结算结果且不重复入账。若接口需要同时给最新角色状态，应将其作为独立的实时视图字段定义。

### 14 同一次世界击杀的直接奖励按物品分别判断容量

一次性关键遭遇和直接发放的怪物奖励适用整份入包或邮件的规则。**已在 PostgreSQL 结算事务中复现。** 配置同一次击杀直接发放两种材料。背包没有空格，其中一种与已有材料同类，可以堆叠。普通怪的直接奖励和关键遭遇分别运行时，都把第一种加进背包，只邮寄第二种。现有结算逐个物品调用容量判断。关键遭遇的完成回执与资产写入仍在同一事务。[直接发放](../requirements/INVENTORY.md#物品发放与现场获取) · [怪物奖励](../requirements/EXPLORATION_REWARDS.md#怪物掉落) · [普通怪的直接发放](../../server/game/expedition_settlement.go#L250) · [关键遭遇的奖励](../../server/game/expedition_encounters.go#L204)

验收时按同次击杀与受领者合并直接奖励。容量不足时整份按期限分封。同一个 tick 的两只怪各有自己的结算，普通地面掉落留在原有拾取路径。测试一次性遭遇、持久重试、多名受领者及失败回滚。

### 15 首发玩法的部署白名单还未贯穿配置与入口

首发开放主世界、附属地图和普通秘境，家园和独立小游戏延后。**已用 `check-config` 核对仓库配置。** 文档引导复制的开发示例包含 `forest-home`。Compose 初始化省略玩法白名单，默认模式仍含试玩 `arena`、`farm`，默认活动有 `arena`。开发示例能继续用于内测，正式部署配置需要显式确定实际可调用的活动和地图。[首发范围](../requirements/README.md) · [复制配置入口](CONFIGURATION.md) · [开发示例](../../server/configs/config.example.json#L90) · [Compose 初始化](../../server/scripts/prepare_compose.py) · [默认模式](../../server/game/catalog/settings.go#L111) · [默认活动](../../server/game/catalog/activities.go#L20)

验收时以实际首发配置打包并启动，核对登录入口、活动列表、取票与跨图开放条件。已开放主世界和秘境照常进入。家园和独立小游戏关闭时，直接调用对应入口也无法取得入场票。

## 本轮补验的来访边界

- 目标世界在来源席位释放后关闭时，持久回执切换到本人第一次出发的位置。重复提交原访问请求仍返回同一张回程票。双宿主联测在来源释放提交时关闭目标，核对回程坐标和唯一席位。另用 PostgreSQL 注入房主离线拒绝。 [来访过图](../../server/game/world_visit_moves.go) · [双宿主联测](../../server/game/native/world_visit_moves_windows_test.go) · [离线回程回归](../../server/game/world_visit_rules_postgres_test.go)
- 房主从原席短断、成功续接及最终续接超时分别有联测。原席过期后，大厅心跳仍存也会清退已有访客并保留原回程坐标。 [房主在线判断](../../server/platform/services/rooms/admission/visit_presence.go) · [来访联测](../../server/game/native/world_visit_moves_windows_test.go)

正式内容及公网拓扑沿用发行验收。代入真实首发地图、活动、成长和掉落表，运行八人同世界、目标公网及跨节点恢复并对账。[首版发行验收](FIRST_RELEASE.md#发行验收)

## 规则确认后的实现差异

下列差异来自基线验收后的规则确认。共用交接和地面掉落的拾取单位沿用现有实现，已确认的任务节点扣减与推进复跑 PostgreSQL 通过。[本轮规则和证据](../requirements/RULES_AUDIT.md#本轮已确认的规则) · [规则合并](../requirements/RULES_AUDIT.md#已确认的规则合并)

首批已完成玩家活动准入、20 秒秘境邀请及唯一任务道具交付保留。真实 PostgreSQL 覆盖并发获准、过期入场失效、同键重试和主动重开。本机三维双人 GNS 验收覆盖准备或掉线时拒绝进入另一场、原席续上、通关领取和返回原图。返回后的玩家可以开始下一场。正式内容、客户端包和公网环境继续按发行验收验证。[并发活动](../../server/game/activity_admission_postgres_test.go) · [邀请](../../server/game/dungeon_invite_postgres_test.go) · [道具交付](../../server/game/shop_quest_items_postgres_test.go) · [三维双人](../../server/game/native/spatial_dungeon_windows_test.go)

| 模块 | 当前差异 | 应验证的场景 |
| --- | --- | --- |
| 账号 | 无可用邮箱的试玩玩家需要有权限的运营手动重置。目前人工重置码限运营账户。[账号需求](../requirements/ACCOUNTS.md) · [资格检查](../../server/platform/services/identity/operator_password.go#L136) | 普通试玩玩家换新密码后仍进入同一存档。无权操作被拒，重置前的密码和会话失效。 |
| 世界 Boss 遭遇 | 当前根据房主重进、传送返回和访客重进采取不同处理。新规则按同场仍有在线、存活的参战者决定保留遭遇。[Boss 规则](../requirements/EXPLORATION_REWARDS.md#大世界-boss-领奖) · [现有联测](../../server/game/native/world_boss_windows_test.go) | 房主掉线重登时，持续参战的队友看到相同血量和强度。最后一名参战者离开后重置未结束的战斗，既有奖励点继续使用原资格和期限。 |
| 世界 Boss 奖励 | 目前从击杀时开始计时，兑换校验资格但不验三维距离。应同普通秘境从奖励点首次开放起计三分钟，并在兑换时检查范围。[共用领奖规则](../requirements/COMMON_RULES.md#领奖资格与结算) · [记录期限](../../server/game/exploration/boss_store.go#L44) · [兑换入口](../../server/game/world_boss_rewards.go#L31) | 延迟开放奖励点后仍有三分钟；地图重开保留原截止。远处和上下层范围外请求均被拒绝，靠近后可消费并领取，重复提交使用原回执。 |
| 谜题复位 | 现有主世界机关提供激活、保存和房间投影。可能卡死的谜题需要恢复到可解状态的复位操作。[谜题与复位](../requirements/WORLDS.md#谜题与复位) · [机关写入](../../server/game/exploration/mechanism_store.go#L34) | 从不可继续的机关布置复位后可以解开。共享场景中的玩家看到同一次变化。复位、重复提交或重进后，已交付道具和已领取的奖励均保留原结果。 |
| 活动成就 | 现有判定接收事件发生时间与活动窗口。需要把可配置的玩家资格门槛纳入统计。[成就需求](../requirements/OBJECTIVES.md#成就) · [目标定义及入账](../../server/game/objectives/catalog.go#L31) | 活动前已达级和活动中达级的玩家分别在开放及达标时开始计数。按事件发生时资格处理延迟到达或重复事件。活动结束后保留已达成者的领取资格。 |
| 游戏内邮件 | 已支持溢出寄送和运营 `by_mail` 补发物品，邮件记录缺标题和正文。[邮件需求](../requirements/MAIL.md) · [现有附件规则](INVENTORY.md#发放与恢复) · [邮件记录](../../server/platform/services/economy/assets/mail.go#L20) | 自动溢出邮件带来源对应的文案，运营补偿的说明与物品同封保存。重试沿用原寄送，附件可正常分封、保存、领取和删除。 |
| 食物与 Buff | 背包有食物类别，现有 Buff 计算支持属性修改及期限。需接上使用入口、一次性生命效果、权威房间的限时状态，以及角色跨场景保留的限制期限。[食物与 Buff](../requirements/FOOD.md) · [现有 Buff 定义](../../simulation/include/astra/sim/buffs.hpp#L31) | 在大世界战斗中用煎蛋给目标复活，生命上限低于或高于 100 时取正确值。在秘境使用、选存活角色或在限制期内复活同一角色时，保留物品和角色状态。验证倒下、切人、重登与过图后的原期限。扣减、复活与限制一起提交或回滚，重试只扣一次。 |
| 战斗命中方式 | 现有三维招式按固定范围命中。战斗定义已确认还要支持按招式配置的武器碰撞箱扫掠。[攻击命中方式](../requirements/COMBAT.md#攻击命中方式) | 同一角色分别使用武器扫掠和固定范围的招式。扫掠能命中两个采样位置之间的目标，并按同一招的遮挡和命中次数规则结算。 |

## 待确认的规则

重构后的首发规则和验收状态另见 [首发玩法规则与验收复核](../requirements/RULES_AUDIT.md)。以下保留本轮审查时记录的待确认项。

| 场景 | 当前行为与需要确定的边界 |
| --- | --- |
| 后续开放家园后，房主从家园退出再登入时的第一站 | 已用 PostgreSQL 和 GNS 核对。家园移动后退出，重新登入点「开始游戏」取得主世界的票，随后明确进入家园才恢复上次保存的家园坐标。需在家园开放前明确是直接续进家园，还是先进入主地图、再恢复家园落点。家园访问、存储与回程仍按其各自规则验收。 [世界与地图](../requirements/WORLDS.md#持久与临时世界) · [家园规则](../requirements/HOME.md) · [家园落点](../../server/game/home_world.go) · [开始游戏](../../server/game/player_save.go) |

## 核对范围与回归证据

这里保留基线审查时使用的模块和入口证据。上面的修复记录补充了本轮结果。[原清单验收](REVIEW_ACCEPTANCE.md)

| 需求范围 | 已核对的入口与代表性证据 |
| --- | --- |
| [账号](../requirements/ACCOUNTS.md)、[存档](../requirements/PLAYER_SAVE.md)、[资料卡](../requirements/PLAYER_PROFILE.md)、[好友](../requirements/FRIENDS.md) | 运营开通、注册初始化、自助注销的冷却与取消、会话续接、改名回执和好友解锁。保留上轮账号与席位删除用例；本轮重跑 `TestPostgresPublicPlayerProfileAndRenamePolicy`、`TestPostgresFriendAccessAndPlayPresence`、`TestPostgresSpatialSafeReturnUsesAuthorityXYZ`，另对换设备后的秘境回程和故障恢复核对了实际入口。 |
| [玩家与世界等级](../requirements/PROGRESSION.md)、[角色](../requirements/CHARACTERS.md)、[装备](../requirements/EQUIPMENT.md)、[编队](../requirements/FORMATIONS.md) | 经验门槛和档位变更、成长材料和金币、好感受领、装备消耗和旧槽位、装备归角色、编队选择和试用配置。重跑 `TestPostgresWorldLevelUnlockAndAdjustment`、`TestPostgresCharacterAffinityUsesKillRosterAndSurvivesArchive`、`TestPostgresCharacterEquipmentConsumesUnlockedGearAndPreservesRankValue`；编队容量、秘境固定试用位和七次突破有既有用例。 |
| [实时战斗](../requirements/COMBAT.md)、[阵亡与复活](../requirements/REVIVAL.md)、[共用规则](../requirements/COMMON_RULES.md) | 复核权威蓄力档位、受击中断、换人退场与仇恨、全灭场景。重跑 `TestSpatialHoldTiersUseReleasePoseAndSharedCooldown`、`TestSpatialChargeInterruptionAndResistance`、`TestSpatialDungeonOutgoingFighterStillTakesItsHit`、`TestSpatialGuardRanksOnEffectiveHitAndResetsAfterLosingFocus`。普通跨图信标和来访复活已有 GNS 证据，任务内信标缺口见第 07 条。 |
| [世界与地图](../requirements/WORLDS.md)、[世界来访](../requirements/WORLD_VISITS.md)、[家园](../requirements/HOME.md)、[探索奖励](../requirements/EXPLORATION_REWARDS.md) | 过图、席位保留、刷新冷却、房主宝箱、共享采集、跨地图掉落资格与领奖点重开。重跑 `TestPostgresWorldBossLocksRosterAndRedeemsAtomically`。已有 `TestPostgresGroundDropsReopenWithWorldAndMap`、`TestPostgresWorldCollectionClaimsHaveOneOwnerAndGeneration`、`TestPostgresWorldVisitApprovalMovesAcrossHostsAndPreservesOrigin` 和家园权威范围用例。保留上轮普通怪结算突发写入测试的范围，1 至 64 个房间的八轮批次。 |
| [任务](../requirements/QUESTS.md)、[成就和目标](../requirements/OBJECTIVES.md)、[秘境](../requirements/DUNGEONS.md) | 核对接取、进入和暂停、对话与专用场景恢复、进度投影、掉线与通关状态、通关资格与领奖。重跑 `TestPostgresStableDefeatAndPassiveObjectives`、`TestPostgresAchievementClaimsAreAtomicAndReplayable`、`TestPostgresDungeonClaimsAreAtomicAndIdempotent`、`TestDungeonCancelsWhenASeatIsStillLoading`、`TestDungeonClearOmitsGhostsButKeepsLivingDisconnectedSeats`。既有报告包含进入资格、截止时有效票、奖励名单和正常回程。 |
| [背包](../requirements/INVENTORY.md)、[邮件](../requirements/MAIL.md)、[体力](../requirements/STAMINA.md)、[商城](../requirements/SHOP.md) | 账号资产、堆叠和分类格数、整份发奖、期限分封、金币与货币、体力恢复与消费。重跑 `TestPostgresSharedBackpackAndMail`、`TestPostgresStaminaRestorationOnlyConsumesOnce`，并用临时用例复现无法领取的商城附件、击杀发奖与重复角色转换的容量处理，以及拾取回执的变化。 |

Windows amd64 上使用隔离的本地 PostgreSQL 19 与当前 GNS 原生库。换设备、商城、任务、地面拾取和直接击杀奖励用临时 Go 测试验证，养成找零用 Go 计算用例核对，部署示例用 `check-config` 核对。这轮另重跑了 12 项既有 PostgreSQL 用例和 6 项既有房间与战斗用例。基线前一轮玩法主包记录 79 项通过，另有单跑的掉落写入压力及平台的账号删除和撤权用例。之前家园准备回归在分组执行时出现一次 GNS `native status -3`，单项重跑通过。

客户端负责输入、交互范围提示、剧情演出、奖励动画及 UI。本轮审查这些行为由服务端提供的状态、权限、回执与通知。真实首发客户端和最终内容的表现由发行验收覆盖。[首版发行验收](FIRST_RELEASE.md#发行验收)
