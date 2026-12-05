# 玩法需求与服务端实现差异

本轮复审以 `32e014cd` 为基线，按照现行玩法需求检查服务端请求、权威房间、数据库和结果回执。首发和后续开放条件沿用各模块需求。前两轮记录分别对应 `0a922a6` 和 `2c23947`。[玩法需求索引](../requirements/README.md) · [共用玩法规则](../requirements/COMMON_RULES.md) · [原清单验收记录](REVIEW_ACCEPTANCE.md)

## 第 20–30 项修正与验收

下文保留了修复前的复现条件和观察结果。按本表跟踪当前实现和具名验收入口。测试使用当前 v1 空库及同一版 Go、原生桥和客户端代码。

| 条目 | 当前行为与对应验收 |
| --- | --- |
| 20 信标与食物 | 食物确认与信标按同一权威次序处理目标。测试用 PostgreSQL 锁暂停回执写入，在该窗口进入信标并尝试切换到目标。分别核对信标先恢复、食物先确认和回滚重试。比对库存、生命和限制到期时间。[联测](../../server/game/native/character_effects_windows_test.go) · [事务回归](../../server/game/food_postgres_test.go) |
| 21 秘境加载 | 同一份入场名单在原期限内逐连接确认实际加载。两名玩家都已收快照时，心跳仍无法开场。重连后旧基线的确认失效。新确认生效后验证挑战继续。[就绪联测](../../server/game/native/dungeon_readiness_windows_test.go) · [超时回归](../../server/game/native/dungeon_combat_test.go) |
| 22 共用效果和 Buff | 配置按场景、战斗状态和目标使用食物。食物和现有技能引用同一个回复效果，核对回血、叠层刷新、优先级互斥、到期恢复，以及跨场景和重登保留时限。[食物及技能联测](../../server/game/native/character_effects_windows_test.go) · [三维跨图](../../server/game/native/food_windows_test.go) |
| 23 主世界谜题 | 复位沿用组内物件的交互权限。两名玩家收到同一结果，组外机关保留。测试覆盖远离原机关时复位、同键异参、重复提交、失败回滚和重新操作。[双客户端联测](../../server/game/native/puzzle_reset_windows_test.go) · [事务](../../server/game/action_receipts_postgres_test.go) |
| 24 家园续玩 | 开放家园后，房主退出再登录回到自己的家园和原位置。离开家园仍回到主世界。访客继续使用自己保存的出发点。[生产宿主家园用例](../../server/game/native/world_lifecycle_windows_test.go) |
| 25 首次出战前换装 | 首次装备改变生命上限前保存旧生命。测试核对增益、减去上限、倒下换装和重试，首次入场读取对应生命存档。[换装回归](../../server/game/growth_equipment_postgres_test.go) |
| 26 来访撤权 | 目标票签发后、抵达前被撤销时拒绝旧票。当前来访与继续游玩返回同一回程票，回到原坐标。有席位的已入场访客按普通档位规则保留。[双宿主 GNS](../../server/game/native/world_visit_moves_windows_test.go) |
| 27 平面仇恨和好感 | 战斗许可由守卫实际锁定的席位决定。远距离命中后仍可养成，击杀结算后没有好感。锁定并击杀的队伍按原成员结算，最后一个锁定解除立即退出战斗。[正常养成与击杀联测](../../server/game/native/planar_aggro_windows_test.go) · [正向仇恨及好感](../../server/game/native/planar_melee_origin_test.go) |
| 28 平面命中归因 | 前摇和命中沿用原输入编号 29，命中有自己的去重序号。切人后、检查点恢复的原角色命中保留来源。三维扫掠继续按原输入和各次命中反馈去重。[切人和回放](../../server/game/native/planar_melee_origin_test.go) · [三维扫掠](../../server/game/native/spatial_strike_test.go) |
| 29 主线暂停支线对话 | 主线期间视图只提供可继续的主线对话，原支线节点保留。主线完成后重新登录恢复支线原对话。[真实席位和续玩联测](../../server/game/native/quest_dialogue_windows_test.go) |
| 30 迟到击杀 | 用事件发生时的参与区间、世界、尝试、节点和主线暂停状态判定资格。离场后迟到和重进后迟到都按原规则记入，同一战果一次。退出期间、接取前和旧尝试的事件被拒绝。[结算回归](../../server/game/quest_participation_postgres_test.go) |

活动清场同时验收持续读取时收到 GNS 离场事件，以及停止读取后通过继续游玩取回持久票。Godot 的确认退场和十秒到期退场沿用源场保存的生命值，在目标图开始正常复活流程。配队写入顺序、场景就绪及食物配置按当前入口更新了设计文档。[限时秘境](../../server/game/native/dungeon_rewards_windows_test.go) · [Godot 回程](../../server/game/native/testdata/godot-dungeon-failure.gd) · [当前服务端设计](GAMEPLAY_DESIGN.md)

## 修复前验收总表

现行需求索引的 22 个专题均已核对至服务端入口或启动校验。当前玩法代码与 `32e014cd` 相同。这次复核后，已确认且仍待修复的实现差异仍为第 20—30 项，共 11 项。其中第 24 项随家园开放，第 27、28 项影响当前发布模板中的平面场景，其余八项涉及首发玩法。配队的旧写入顺序属于设计说明滞后，已有提交失败的故障注入回归。[现行需求索引](../requirements/README.md) · [第四轮复审](#第四轮复审) · [第三轮补查](#第三轮补查) · [第三轮复审](#第三轮复审)

| 现行需求 | 服务端入口及已验证情形 | 当前差异或发行验证 |
| --- | --- | --- |
| [账号与游戏会话](../requirements/ACCOUNTS.md) | 运营开通、用户名和密码、邮箱可选、重置后旧会话失效、存档保留及原席接管。真实数据库也验证了可选的自助注销、30 天取消期和运营删除。[试玩开通](../../server/game/player_save_postgres_test.go) · [运营开通和重置](../../server/platform/backend/operator_account_provision_postgres_test.go) · [账号注销](../../server/platform/backend/account_deletion_worker_postgres_test.go) · [换设备及宿主故障](../../server/game/native/authority_failover_windows_test.go) | 正式邮件投递依赖部署时的 SMTP。涉及过图的接管见对应场景。 |
| [玩家存档与续玩](../requirements/PLAYER_SAVE.md) | 建号事务初始化唯一存档、主角及教程。续玩入口验证原席、私人任务、普通副本回程、保留生命、永久附图坐标及安全点。Boss 中断从安全点继续。[续玩入口](../../server/game/player_save.go#L233) · [位置与血量回归](../../server/game/player_progression_postgres_test.go) · [专属剧情及秘境](../../server/game/native/spatial_dungeon_windows_test.go) | 未到访时撤权见 26，主线暂停后的支线对话见 29，家园第一站见 24。 |
| [玩家资料卡](../requirements/PLAYER_PROFILE.md) | 公开资料读取、显示名与用户名、默认头像和背景、已解锁装饰、生日固定、九个展示位及按当前装备读取角色。改名扣道具和重放同一结果，首发发放开关默认关闭。[资料卡入口](../../server/game/profile/profile.go#L292) · [资料卡回归](../../server/game/player_profiles_postgres_test.go) | 公开页面和角色详情画面随正式客户端验收。 |
| [好友](../requirements/FRIENDS.md) | 5 级解锁、待申请重复拒绝、确认与解除、实时入场才在线、秘境中禁止解除及解除后撤销好友来访。[玩法校验](../../server/game/player_social.go) · [好友权限和在线](../../server/game/player_social_postgres_test.go) · [来访撤权](../../server/platform/backend/personal_world_visits_postgres_test.go) | 已入场续接和未抵达的来访票是两个边界，后者见 26。 |
| [玩家等级与世界等级](../requirements/PROGRESSION.md) | 七个突破门槛、经验留存、满级折算加入整份奖励、解锁时升档、24 小时调整冷却及房主独处。遭遇首击锁定档位，调整用于下一场。战斗人数定档由平面 GNS 多人夹具复跑，三维首击与脱战用原生回归核对。[等级与整份奖励](../../server/game/player_world_level_postgres_test.go) · [三维定档](../../server/game/native/spatial_guard_ai_test.go#L66) · [多人定档](../../server/game/native/world_combat_windows_test.go) | 正式怪物和掉落数值随首发内容验收。平面战斗状态见 27。 |
| [角色成长](../requirements/CHARACTERS.md) | 角色获取、1 到 80 级、七次突破、重复获取与命座、三条技能线、试用角色和自有角色的好感区别。验证消耗、找零、回滚、好感解锁及房内成长补投。[成长入口](../../server/game/growth.go#L147) · [逐级成长](../../server/game/character_growth_rules_test.go) · [技能](../../server/game/growth_skills_postgres_test.go) · [好感与档案](../../server/game/character_affinity_postgres_test.go) | 首次入队角色换装的生命见 25，平面仇恨及好感见 27，正式角色的模板和招式随内容验收。 |
| [角色装备](../requirements/EQUIPMENT.md) | 一光锥六圣物槽、角色级共用、按命途装备、锁定与解锁、消耗时清空原槽、词条及套装、升级及精炼。秘境准备期间按确认状态控制换装，新装备的属性由场景装配。[配装和实例](../../server/game/growth_equipment_postgres_test.go) · [装备投入与锁定](../../server/game/character_growth_rules_test.go) · [公开匹配准备](../../server/game/native/dungeon_lifecycle_windows_test.go) | 已记录生命的角色沿用旧血量与新上限。首次出战前换装见 25。 |
| [常用配队与出战](../requirements/FORMATIONS.md) | 1 至 8 队、未出战队可清空、出战队至少一人、脱战编辑、掉线保留及切人保留原因果。数据库拒绝配队提交时，权威操控角色和存档都保留旧队。[常用队容量](../../server/game/formation_lineups_postgres_test.go) · [房内操作](../../server/game/formation_http.go#L38) · [提交失败联测](../../server/game/native/spatial_campaign_windows_test.go#L104) | 旧写入顺序的说明见 [第四轮文档复核](#配队设计说明仍使用旧的写入顺序)。 |
| [实时战斗](../requirements/COMBAT.md) | 三维位置与保护区判定、范围和扫掠、命中来源编号、蓄力与冷却、打断、三维仇恨、离席后原箭仍命中及场景回放。[三维命中和仇恨](../../server/game/native/spatial_guard_ai_test.go) · [武器扫掠及回放](../../server/game/native/spatial_strike_test.go) · [离席和投射物](../../server/game/native/spatial_campaign_windows_test.go) | 平面仇恨和命中编号见 27、28。正式端的移动、起手和命中表现随客户端验收。 |
| [阵亡与复活](../requirements/REVIVAL.md) | 自动切换存活成员、全队倒下、主动及到期复活、信标范围、访客跨图信标及接管、教程重进、探索意外恢复 20% 血量。[权威复活](../../server/game/player_revival.go) · [复活联测](../../server/game/native/world_revival_windows_test.go) · [信标与全队生命](../../server/game/native/world_beacon_windows_test.go) | 信标和食物竞争见 20。UI 提示属于客户端。 |
| [世界与地图](../requirements/WORLDS.md) | 持久主附地图、私人任务地图及临时秘境路径。机关能保存世界、地图和物件，房间按区同步。已复跑当前首发清单的实际入场和独立世界状态。[世界持久化](../../server/game/world_lifecycle_postgres_test.go) · [机关](../../server/game/world_object_store_postgres_test.go) · [首发启动联测](../../server/game/native/launch_config_windows_test.go) | 可卡住谜题的复位见 23。首发三维地图和流送随发行内容验收，独立小游戏按后续计划开放。 |
| [世界来访](../requirements/WORLD_VISITS.md) | 5 级解锁、默认好友申请、20 秒审批、房主在线、好友直入、连续来访、离场回原点、已入场访客保持原许可及主线互斥。[来访入口](../../server/game/world_visits.go#L22) · [审批时限](../../server/game/world_visit_rules_postgres_test.go) · [双宿主来访与回程](../../server/game/native/world_visit_moves_windows_test.go) | 目标签票后、实际抵达前撤权见 26。 |
| [世界探索与奖励](../requirements/EXPLORATION_REWARDS.md) | 怪物刷新和触发条件、竞争采集、房主宝箱、同世界跨地图掉落、资格期限、Boss 保留及兑换。真实 PostgreSQL 补验同一次击杀的两个素材对象。满堆叠的素材留在原处，另一种照常领取。腾出该堆叠的容量后原对象可领，重试只到账一次。[采集](../../server/game/exploration_collections_postgres_test.go) · [开箱与跨地图名单](../../server/game/native/world_combat_windows_test.go) · [地面领取](../../server/game/exploration_loot_instance_postgres_test.go) · [Boss 奖励](../../server/game/world_boss_rewards_postgres_test.go) | 正式掉落表的内容与数值随首发地图验收。 |
| [任务](../requirements/QUESTS.md) | 教程、接取与参与、等级或区域门槛、单人主线、动作限制、目标过滤、私人场景、任务秘境、主动重开、一次性交付、房间补投和奖励。[任务入口](../../server/game/quest_http.go#L78) · [任务事务与重开](../../server/game/quest_rules_postgres_test.go) · [唯一物品](../../server/game/shop_quest_items_postgres_test.go) · [房间补投](../../server/game/quest_guard_stages_postgres_test.go) | 主线暂停支线对话、延迟击杀在退出再入时漏记，见 29、30。 |
| [秘境](../requirements/DUNGEONS.md) | 登录后单人、本世界组队、公开匹配、邀请与准备、试用位、资格与时段、剧情/机关/战斗通关、失败与领奖、限次、房主退出及回原世界。也已验证无人留场关闭、旧票无法续接。[入场入口](../../server/game/activities.go#L65) · [组队联测](../../server/game/native/dungeon_party_windows_test.go) · [三维挑战](../../server/game/native/spatial_dungeon_windows_test.go) · [个人领奖](../../server/game/native/dungeon_rewards_windows_test.go) | 快照心跳和场景加载完成需分别处理，见 21。活动清场通知的验证见下文。 |
| [成就与通行证目标](../requirements/OBJECTIVES.md) | 一项条件、账号级判定、开放时段和事件发生时等级、主线期间消费符合条件的事件、成就三态、关闭后领奖及奖励回滚。[目标入口](../../server/game/objectives/achievements.go#L52) · [成就与门槛](../../server/game/player_achievements_postgres_test.go) · [行为事件](../../server/game/player_objectives_postgres_test.go) | 首发确认为目标统计。通行证正式赛季与奖励取活动配置。第 30 项的延迟事件已计入成就。 |
| [家园](../requirements/HOME.md) | 后续开放。好友及离线访问、独立世界、编辑授权变化、家具回收与转赠、无战斗状态和从家园参加组队准备已走正式入口。[家园联测](../../server/game/native/world_lifecycle_windows_test.go) · [家园再集合](../../server/game/native/dungeon_party_windows_test.go) | 房主从家园正常退出后直接续进家园见 24。 |
| [背包](../requirements/INVENTORY.md) | 单账号资产、五类格数、999 堆叠、唯一物品、无符号 64 位币种余额、销毁、整份发放和溢出分封。现场采集和地面拾取按各自容量策略。[背包入口](../../server/game/backpack/backpack.go#L57) · [背包、溢出及唯一性](../../server/game/inventory_postgres_test.go) | 食物的扣减与状态交错见 20。 |
| [食物与 Buff](../requirements/FOOD.md) | 太阳煎蛋的角色归属、成功重试、道具与房间投影、过图保留三分钟限制及重登读取有回归。[食物入口](../../server/game/food.go#L48) · [事务](../../server/game/food_postgres_test.go) · [三维跨场景联测](../../server/game/native/food_windows_test.go) | 信标竞争见 20，共用效果及一般首发食物见 22。 |
| [游戏内邮件](../requirements/MAIL.md) | 标题、正文、运营补偿、长短期附件分封、整封容量、拥挤后重试、重复领取、附件到期及删除。第二封邮件写入失败时整份操作回滚。[邮件入口](../../server/game/mail/mail.go#L22) · [邮件及附件回归](../../server/game/inventory_postgres_test.go) | 游戏内投递与外部 SMTP 各自验收。 |
| [领奖体力](../requirements/STAMINA.md) | 300 上限、每日恢复 400、按经过时间与阶段补算、道具可超自然上限及幂等，扣体力与秘境/Boss 兑换同事务。[阶段恢复](../../server/game/stamina/stamina_test.go) · [消耗入口回归](../../server/game/player_stamina_test.go) · [秘境兑换](../../server/game/dungeon_rewards_postgres_test.go) · [Boss 兑换](../../server/game/world_boss_rewards_postgres_test.go) | 正式活动的消耗量和恢复阶段取发布配置。 |
| [商城兑换](../requirements/SHOP.md) | 多币种商品、开放时段、余额精确、扣款与邮件、同键重试、同键异参以及回执失败回滚。[商城入口](../../server/game/shop/shop.go#L102) · [商城事务回归](../../server/game/shop_quest_items_postgres_test.go) | 商品及价格随策划配置验收。 |

共用规则按调用链核对。任务与秘境争用活动名额、来访席位与开始主线互斥均有并发回归。任务、宝箱、成就、秘境与 Boss 都通过实际事务复核奖励、回执及容量。取消、撤权、晚到战果及效果竞争的差异见第 20、21、26、29、30 项。例如 `TestPostgresDungeonWaitsForAllocatedTeammate` 验证第二席未入场时继续等待。第二席已收到网络快照且仍未完成场景加载时，目前会提前开打，见第 21 项。[共用规则](../requirements/COMMON_RULES.md) · [活动竞争](../../server/game/activity_admission_postgres_test.go) · [来访与主线并发](../../server/game/world_admission_postgres_test.go) · [既有加载测试](../../server/game/native/dungeon_readiness_windows_test.go) · [第 21 项复现](#21-秘境收到快照心跳就开打)

### 修复前的全量验收

Windows amd64 上用隔离 PostgreSQL 17 容器、现有 Release 原生库和 GNS 执行基础验收。一次全量运行中，144 项必过用例通过了 143 项。`TestPostgresDungeonActivityCutoffKeepsIssuedEntry` 在等待 UDP 退场事件时超时，命令退出码为 1。用同版代码单跑该用例三次均通过，独立空库装配的九个验收场景也实际通过。[验收脚本](../../server/scripts/test_postgresql.py) · [限时秘境回归](../../server/game/native/dungeon_rewards_windows_test.go#L200)

另观察了活动到期后的通知、关房和持久回程。持续读取 GNS 时收到退场事件。暂停读取直到清场完成后，只看到传输断开。两次都确认房间已关闭、回程已持久化，并可从原退场接口取到去本人主世界的票。全跑中的通知超时仍记为待复验的现象，当前证据能确认持久回程。正式客户端在通知错过时的回程表现随发行验证。[清场与回程入口](../../server/game/dungeon_lifecycle.go#L55) · [持久回程](../../server/game/dungeon_returns.go)

```powershell
$env:ASTRA_TEST_DROP_BURST_ROUNDS = '1'
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/bridge/Release/astra_native.dll
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/bridge/Release/astra_native.dll -- ./game/native '-run=^TestPostgresDungeonActivityCutoffKeepsIssuedEntry$' -count=3 -v
```

验收范围以表中的入口、条件和证据为准。已确认差异的关闭依据是原触发条件的回归与同一候选提交的基础验收。正式三维地图、打包客户端和目标公网八人属于发行联测，其使用的真实配置和网络是这部分的验收条件。[发行验收](FIRST_RELEASE.md#发行验收)

## 第四轮复审

### 29 主线开始时清除了支线对话的续播标记

**已用真实 PostgreSQL、GNS 和正式任务、续玩接口复现。** 玩家在共享主世界开始一段支线对话，存档可返回它的对话节点。进入主线后，支线显示已暂停，并保留原进度节点，但持久的 `playing` 被清为 false。主线完成后支线恢复参与，释放席位后通过「开始游戏」重进，续玩数据缺少原本已开始的对话。现行设计要求主线暂停支线时保留正在播放的对话。[主线与支线规则](../requirements/QUESTS.md#主线与首次进入) · [暂停与恢复设计](GAMEPLAY_DESIGN.md#主线与来访) · [清除播放标记](../../server/game/quests/main.go#L56) · [存档对话读取](../../server/game/quest_http.go#L40) · [续玩入口](../../server/game/player_save.go#L233)

验收覆盖在主线中只提供当前主线的续播节点，完成主线后恢复原来已开始的支线对话。再核对主动结束支线、放弃以及已结束的对话分别按各自的规则处理。

### 30 同一支线退出后重新参与，晚到的有效击杀漏记

**已用真实 PostgreSQL、正式战果接收和重复投递复现。** 玩家在同一支线节点内完成两次有效击杀。第一笔已入库，第二笔进入战果投递后暂缓处理。玩家主动退出支线后又进入，沿用原节点和第一笔计数。随后投递第二笔战果并重复提交，相关成就正确记录两次击杀，任务仍只有一次。任务按投递时的参与状态判定，重新参与时重写了该节点的计数起点，把实际发生在上一段有效参与期间的击杀排除在外。[支线参与与计数](../requirements/QUESTS.md#任务与参与) · [事件发生与延迟结算](GAMEPLAY_DESIGN.md#成就与通行证) · [战果接收](../../server/game/drop_journal.go#L21) · [参与起点](../../server/game/quests/catalog.go#L259) · [击杀资格](../../server/game/quests/defeats.go#L37)

验收应在确认仍是同一次任务、同一个节点的前提下，补记参与期间的有效击杀并防止重复计数。任务离场期间的击杀、主线暂停期间的无效击杀、旧节点或已重开的任务轮次产生的战果，继续按各自规则过滤。

### 配队设计说明仍使用旧的写入顺序

设计文档仍写作房间先接受阵容，数据库写入中断后由检查点补写。现行规则由房间先校验、事务提交阵容和待应用修订，房间随后应用已提交内容。三维 GNS 和真实 PostgreSQL 的故障注入让提交失败，实测存档与下一帧的操控角色均保留原队。清单记录这处说明差异。[旧说明](GAMEPLAY_DESIGN.md#角色养成) · [现行规则第 08 项](../requirements/RULES_AUDIT.md#服务端合并验收) · [入房配队操作](../../server/game/formation_http.go#L64) · [故障注入回归](../../server/game/native/spatial_campaign_windows_test.go#L104)

### 补查通过的路径

Windows amd64 上使用隔离 PostgreSQL 和正式 GNS 原生库复查。单人普通秘境掉线，以及已开打的多人秘境所有玩家掉线，都关闭旧场次。旧凭据被拒绝，「开始游戏」回到自己的主世界。另通过匹配取消准备、房主主动退场、首次命中锁定遭遇强度、主线与附属地图访客的互斥、普通道具与邮件整份入账、体力道具只消耗一次、资料卡与好友权限和运营重置旧会话等定向回归。临时 `go test -overlay` 用例记录两处任务差异；覆盖范围以列出的入口和场景为准。[秘境掉线规则](../requirements/DUNGEONS.md#秘境掉线与返回) · [秘境联测](../../server/game/native/dungeon_lifecycle_windows_test.go) · [验收入口](../../server/scripts/test_postgresql.py)

## 第三轮补查

### 26 来访权限已撤销，未抵达的交接仍返回旧票

**已用真实 PostgreSQL、双宿主 GNS 和正式 HTTP 接口复现。** 访客从自己世界的 `x=480` 出发，房主批准申请，服务端释放来源席位并签发目标票。访客尚未入场时，房主关闭来访，数据库已删除对应的目标席位。票面仍有约 20 秒有效期时，查询当前来访和「开始游戏」都返回 HTTP 200 及同一张旧票。目标宿主实际拒绝入场，且继续游玩没有使用已记录的原出发位置。[来访规则](../requirements/WORLD_VISITS.md#离场与续接) · [交接和回退](../requirements/COMMON_RULES.md#目标世界和落点) · [撤销未入场席位](../../server/platform/services/rooms/admission/visit_requests.go#L262) · [返回缓存票](../../server/game/world_visit_moves.go#L173) · [继续交接](../../server/game/world_visit_moves.go#L201) · [重读票据](../../server/game/scene/visit_store.go#L82)

验收覆盖目标票签发前、签发后到抵达前，以及已经入场三个时间点。未抵达的票被撤销后，查询应报告真实交接状态，继续游玩应使用该次来访记录的回退位置。同一交接在重试时只保留一个有效席位。房主改档时，已入场的访客按原规则继续来访。[签发前拒绝回归](../../server/game/world_visit_rules_postgres_test.go#L137) · [生产双宿主回归](../../server/game/native/world_visit_moves_windows_test.go)

### 27 平面地图的远距离命中错误触发战斗限制和好感

**已用真实 PostgreSQL、GNS 和正式角色养成接口复现。** 在平面探索地图上，角色与守卫距离 1,600 地图单位，守卫侦测范围为 200。玩家全程站在原地，普通箭命中后养成接口返回 `409 character_growth_in_combat`。击杀后角色获得 10 点好感经验。同键、同参数的养成请求在战斗计时结束后成功。规则允许远距离命中定档，战斗状态及击杀好感分别以怪物锁定和参战编队为条件。现有平面房间按战斗事件给来源及目标刷新五秒计时，并为击杀的贡献者快照编队。当前发布模板开放的三个模式使用平面场景。[战斗状态与好感](../requirements/COMBAT.md#实时战斗) · [配置](../../server/configs/config.launch.json#L12) · [养成拒绝](../../server/game/growth_room.go#L27) · [好感编队](../../server/game/native/formation_expedition.go#L380) · [战斗计时](../../server/game/native/formation_edit.go#L262)

验收覆盖怪物始终未锁定、主动锁定和解除最后一个锁定。远距离命中可定档，未被锁定的角色可继续养成，也不会得到该次击杀的好感。现有三维「仇恨范围外命中仍可养成且无好感」用例在本次补查中通过。[三维对照回归](../../server/game/native/spatial_guard_ai_test.go#L114)

### 28 平面近战命中事件缺少原输入编号

**已用真实 C++ 原生桥和探索房间模拟复现。** 命令编号 `29` 的近战被接受，前摇事件携带该编号。第 8 tick 命中守卫并造成 10 点伤害，命中事件缺少 `Origin`。房间直接从 `Origin` 填充网络消息的预测来源，因此该命中无法按原输入编号关联客户端已播的反馈。三维武器扫掠的定时命中与回放用例在本次补查中通过。[命中同步规则](../requirements/COMBAT.md#实时战斗) · [平面命中事件](../../server/game/native/expedition.go#L560) · [平面前摇标记](../../server/game/native/arena.go#L270) · [网络写入](../../server/platform/core/netcode/record_events.go#L101) · [三维对照回归](../../server/game/native/spatial_strike_test.go#L14)

验收在平面与三维场景分别核对输入、前摇、命中及回放的动作编号。同一招命中多个目标时，每次命中属于原动作且各反馈可去重。切人后，仍在场的原出招角色保留该次攻击的因果及动作编号。[战斗与切人](../requirements/FORMATIONS.md)

### 补查通过的路径

Windows amd64 上，真实 PostgreSQL 定向验收通过了以下路径。房间联测使用当前原生桥和 GNS。三项新增复现使用独立的临时 `go test -overlay` 用例，记录的是当前实际行为。[PostgreSQL 验收入口](../../server/scripts/test_postgresql.py)

| 流程 | 实际通过的边界 |
| --- | --- |
| 任务与角色养成 | 主线主动重开后仍保留已提交的唯一物品交付，支线对话重进续接，取消请求后房间补投，角色升级写入失败后整笔回滚。 |
| 秘境与世界交接 | 单人、公共匹配秘境回到实际出发的世界，房间重开后续办回程，生产过图宿主退出后重新入场，目标在签票前关闭时回到原出发位置。 |
| 奖励与账号 | 秘境领奖幂等、Boss 名单和兑换的事务、背包和邮件交付、商城事务、按事件发生时判定成就等级门槛、运营开通可登录的试玩账号。 |

以上是列出的入口与交错路径的验收记录。正式三维首发内容、打包客户端和目标公网八人同房仍待发行验收。[发行验收](FIRST_RELEASE.md#发行验收)

## 第三轮复审

### 20 信标先复活，煎蛋仍被消耗并进入冷却

**已用真实 PostgreSQL、GNS 和正式食物接口复现。** 在角色倒下、本队仍能行动时使用煎蛋，以数据库锁暂缓最终回执写入。同时让操控角色走进信标，目标已经被信标回到 **200 HP**。释放事务后，食物接口仍返回成功并声称目标复活至 **100 HP**，实际房间仍为 **200 HP**，背包却少了一枚煎蛋，目标也获得了三分钟食物复活限制。[食物规则](../requirements/FOOD.md) · [信标规则](../requirements/REVIVAL.md#重生信标) · [食物资格、扣减和补投](../../server/game/food.go#L121) · [房间应用效果](../../server/game/native/character_effect.go#L13)

食物写入前读取一次房间的倒地状态。提交前同一目标仍可被信标改变。房间收到已提交的效果时，看到目标存活便跳过回血，同时确认了新配队修订。验收应让信标和食物以两种顺序发生，核对权威生命、道具、限制和回执。信标先复活时，食物操作须保留库存和原限制。食物先复活时，同键重试只消耗一次。提交失败仍须可重试。[既有事务回归](../../server/game/food_postgres_test.go) · [既有跨图联测](../../server/game/native/food_windows_test.go)

### 21 秘境收到快照心跳就开打

**已用真实 PostgreSQL 和双席 GNS 匹配复现。** 第二名玩家用有效票入场并确认网络基线，房间继续等待。随后该连接只上报一条已收到快照的普通心跳，三 tick 后已经解锁移动并出现敌人。心跳表达的是网络客户端收到权威快照，服务端据此计入已加载人数。协议缺少本趟场景实际加载就绪的确认。[秘境加载规则](../requirements/DUNGEONS.md#组队准备与开场) · [秘境开场判定](../../server/game/native/dungeon_combat.go#L159) · [心跳处理](../../server/platform/core/netcode/room.go#L1105) · [SDK 普通心跳](../../client/network/Astra.Network/GameClient.cs#L731)

验收需要让第二席保持场景加载中，同时继续接收快照和发送心跳。挑战计时和敌人应等名单上的所有席位加载完成后再开始。缺少加载完成确认时，按本场原有期限取消并送回已入场玩家。加载中重连须沿用当次入场期限。[现有等待第二席回归](../../server/game/native/dungeon_readiness_windows_test.go)

### 22 首发食物只能引用复活效果

**源码确认。** 配置可以填写物品、复活效果键和是否允许战斗中使用。效果目录固定为 `revival_effects`，运行入口固定检查永久主世界和倒下的自有出战角色。服务端可配置太阳煎蛋式复活及复活限制。首发规则还要求食物和技能可引用共用效果，食物能配置场景和目标，并支持给存活角色一次性回血或施加可叠层、互斥的限时属性 Buff。[食物和共用 Buff 需求](../requirements/FOOD.md) · [食物配置类型](../../server/game/food_rules.go#L12) · [运行时目标判定](../../server/game/food.go#L121)

验收可用存活角色的回复食物和一个带期限的属性 Buff，核对场景、目标、战斗状态、叠加、互斥和到期。食物和技能引用同一个已声明效果时，应按该效果的同一套规则生效。扣减与回执继续通过原有事务、失败重试和过图验证。

### 23 可卡住的主世界谜题仍缺复位入口

**继续追踪已知差异，源码复核。** 主世界机关提供激活写入和房间投影。遇到需要还原机关或道具才能继续的谜题，服务端缺少按谜题范围提交的复位操作。首发是否能触发该差异取决于所配谜题。[确认的复位规则](../requirements/WORLDS.md#谜题与复位) · [当前机关入口](../../server/game/world_objects.go#L17) · [机关存储](../../server/game/exploration/mechanism_store.go#L34)

验收从一套确实卡住的机关布置开始，由有交互权的玩家重置。多人对同一次复位看到一致的状态，重开地图后仍能继续解题。复位和重试保留永久解锁、已开宝箱、已交付唯一道具及领奖结果。

### 24 家园的续玩入口落在主世界

**已用启用家园的生产宿主、PostgreSQL 和 GNS 复现。** 房主在自己的 `forest-home` 移动，数据库已经保存 `x=400`。注销并确认旧席释放后，重新登录点「开始游戏」取得 `expedition` 的票。再次明确进入家园时回到 `x=400`。家园保存了位置，普通家园离席和重新入场之间缺少「上次在家园」的持久选择。现有 `home_landing` 用于待完成的家园回程，抵达后会清除。[家园的续玩规则](../requirements/WORLDS.md#持久与临时世界) · [家园开放范围](../requirements/HOME.md) · [存档写入](../../server/game/player_resume.go#L31) · [回程抵达](../../server/game/scene/arrival.go#L52) · [继续游玩](../../server/game/player_save.go#L269)

家园属于首发后的版本。验收在家园开启时分别从房主家园、主世界和他人家园退出，确认第一站及坐标遵循各自规则。保留访客回到原出发点和家园期间保留冒险角色状态的回归。[世界来访回程](../requirements/WORLD_VISITS.md#离场与续接)

### 25 新角色首次出战前换装，会按新上限初始化生命

**已用真实 PostgreSQL、GNS 及获得角色、换装、调整出战队的正式接口复现。** 获得一级远射手后，换装前生命上限为 **200**。在该角色首次出战前穿上提供 20 点生命的圣物，背包和配装已提交，但该角色仍无生命存档。在信标之外首次编入当前战斗队伍时，权威快照显示 **220/220**。按换装的保留规则，此时应是 **200/220**。[装备的生命值规则](../requirements/EQUIPMENT.md#穿戴与锁定) · [换装后的生命处理](../../server/game/growth.go#L466) · [已存生命检查](../../server/game/growth_equipment.go#L502) · [出战初始化](../../server/game/native/spatial_formation.go#L78)

现行换装只调整已有生命记录的角色。首次出战时，缺省生命值用当前装备后的上限填充。验收覆盖角色首次出战前增减生命上限、已有生命记录时换装、倒下后换装，以及在信标内真正回满的路径。

### 本轮验证范围

Windows amd64 上在 `server/` 运行 `go test ./game/...`。真实 PostgreSQL 空库运行 `./game` 全包，84 个顶层用例通过。全包默认跳过的掉落突发用例以 `ASTRA_TEST_DROP_BURST_ROUNDS=1` 单跑，1、8、16、32、64 房间的五组全部通过。生产 GNS 联测与四个临时 `go test -overlay` 复现使用同一版源码和原生桥。复现断言当前行为，步骤和观测结果保存在各条差异中。[验收入口](../../server/scripts/test_postgresql.py) · [掉落突发用例](../../server/game/guard_burst_postgres_test.go)

| 模块 | 本轮通过的代表性服务端回归 |
| --- | --- |
| 账号、存档、资料卡与好友 | `TestPostgresTrialAccountAccess`、`TestPostgresOperatorPasswordPolicyAcrossHosts`、`TestPostgresSelfDeletionCooldownAndCancellation`、`TestPostgresPublicPlayerProfileAndRenamePolicy`、`TestPostgresFriendAccessAndPlayPresence` |
| 玩家等级、角色成长、装备与编队 | `TestPostgresWorldLevelUnlockAndAdjustment`、`TestPostgresCharacterReachesEightyThroughSevenBreakthroughs`、`TestPostgresCharacterAffinityUsesKillRosterAndSurvivesArchive`、`TestPostgresCharacterEquipmentIsSharedByFormations`、`TestPostgresSavedFormationLimit` |
| 主世界、来访、探险、Boss 与复活 | `TestPostgresWorldVisitApprovalMovesAcrossHostsAndPreservesOrigin`、`TestPostgresVisitorRevivesAtPersonalBeaconAcrossMaps` 及 `AutomaticRevivalSurvivesDeviceTakeover`、`TestPostgresWorldCollectionClaimsHaveOneOwnerAndGeneration`、`TestPostgresGroundDropsReopenWithWorldAndMap`、`TestPostgresWorldBossRetainsParticipantsAndDefeat` |
| 任务、成就与活动准入 | `TestPostgresQuestRoomProjectionRecoversAfterInterruptedDelivery`、`TestPostgresQuestItemChecksConsumptionAndRetry`、`TestPostgresAchievementLevelGateUsesEventOccurrence`、`TestPostgresAchievementClaimsAreAtomicAndReplayable`、`TestPostgresQuestAndDungeonCompeteForOneActivitySlot` |
| 秘境的组队、通关与回程 | `TestPostgresDungeonPartyAdmissionAndReturn`、`TestPostgresDungeonActivityCutoffKeepsIssuedEntry`、`TestPostgresDungeonRewardsUseCompletionRoster`、`TestPostgresDungeonStoryUnlockTrialAndQuota`、`TestPostgresDungeonReturnResumesWhenWorldReopens`、`TestPostgresSpatialDungeonEntryAndClear` |
| 战斗、食物、背包、邮件、体力与兑换 | `TestSpatialWeaponSweepUsesTimedContactAndSurvivesReplay`、`TestSpatialChargeInterruptionAndResistance`、`TestPostgresSpatialFoodRevivalSurvivesPassageAndLogin`、`TestPostgresSharedBackpackAndMail`、`TestPostgresStaminaRestorationOnlyConsumesOnce`、`TestPostgresShopUsesExactBalanceAndAtomicReceipt` |

首发配置启动联测仍使用 `expedition`、`forest-chamber` 和 `forest-trial` 三张平面地图。正式三维地图、打包客户端和目标公网八人同房属于发行验收。上述证据覆盖列出的流程与边界。[发布模板](../../server/configs/config.launch.json#L10) · [启动联测](../../server/game/native/launch_config_windows_test.go) · [发行验收](FIRST_RELEASE.md#发行验收)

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

世界 Boss 的遭遇保留和奖励点范围已完成。PostgreSQL 与双人 GNS 覆盖未参战访客留在附近、队友继续参战时房主掉线或切图、最后一人移离后重置、击败后重开仍保留结果。兑换核对三维距离、地图可达性和角色是否存活，并保留原成功回执。奖励点开放 60 秒，全员领完或到期后留出 10 秒再刷新 Boss。[Boss 联测](../../server/game/native/world_boss_windows_test.go) · [兑换回归](../../server/game/world_boss_rewards_postgres_test.go)

三维招式支持固定范围和武器碰撞箱扫掠。房间回归覆盖相邻采样之间命中、墙体和高度、切换角色、跨步去重及从检查点恢复。[近战配置](../network/SPATIAL_WORLD.md#近战命中) · [攻击回归](../../server/game/native/spatial_strike_test.go)

无邮箱的试玩账号支持由有权限的运营手动重置密码。PostgreSQL 回归覆盖权限、原账号与原存档、旧密码和会话撤销、重复操作和审计。[运营入口](ACCOUNTS.md#运营重置试玩密码) · [账号回归](../../server/platform/backend/operator_account_provision_postgres_test.go)

游戏内邮件已保存、读取与归档标题和正文。PostgreSQL 回归覆盖来源模板、长短期附件分封、运营补偿，以及仅修改正文时拒绝复用原请求键。[邮件配置及接口](INVENTORY.md#发放与恢复) · [邮件回归](../../server/game/inventory_postgres_test.go)

活动成就支持玩家等级门槛。PostgreSQL 回归覆盖升到门槛前的迟到事件、达标后事件、重复统计、活动结束时的边界与结束后的领取。[成就回归](../../server/game/player_achievements_postgres_test.go) · [配置](CONFIGURATION.md#成就与通行证)

太阳煎蛋在永久主世界内允许战斗中使用。服务器一次提交物品、生命值、三分钟限制和回执。PostgreSQL 用例覆盖提交失败、回执重投、过图前补送和旧检查点写入。正式 GNS 用例用战斗打倒队友，确认复活及过图后的血量，再核对重登后的原期限。[食物事务](../../server/game/food_postgres_test.go) · [食物联测](../../server/game/native/food_windows_test.go)

| 模块 | 当前差异 | 应验证的场景 |
| --- | --- | --- |
| 谜题复位 | 现有主世界机关提供激活、保存和房间投影。复位差异继续记录在[第三轮复审第 23 项](#23-可卡住的主世界谜题仍缺复位入口)。 | 从不可继续的机关布置复位后可以解开。共享场景中的玩家看到同一次变化。复位、重复提交或重进后，已交付道具和已领取的奖励均保留原结果。 |

房内配队的提交失败和自动跨图复活的换设备回执已修复。真实 PostgreSQL 和 GNS 覆盖提交失败后保留原操控角色、目标已发票时换设备、旧票失效及抵达确认。[规则合并第 08、09 项](../requirements/RULES_AUDIT.md#服务端合并验收)

## 待确认的规则

重构后的首发规则和验收状态另见 [首发玩法规则与验收复核](../requirements/RULES_AUDIT.md)。以下保留本轮审查时记录的待确认项。

| 场景 | 当前行为与需要确定的边界 |
| --- | --- |
| 后续开放家园后，房主从家园退出再登入时的第一站 | 现行世界需求指定在家园原图和位置续玩。当前差异与实测结果见[第三轮复审第 24 项](#24-家园的续玩入口落在主世界)。[世界与地图](../requirements/WORLDS.md#持久与临时世界) |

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
