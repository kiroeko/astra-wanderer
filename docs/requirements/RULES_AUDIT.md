# 首发玩法规则与验收复核

本次复核基于服务端提交 `eebc61e`。规则整体偏复杂，主要集中在跨场景操作。玩家从访客世界进秘境后换设备，再遇到房主离开时，服务端要同时处理会话、来访授权、回程落点和已取得的奖励资格。账号、资料卡、好友和体力等规则更集中。本文按已对齐的 17 个首发模块及后续家园核对。[玩法索引](README.md) · [共用规则](COMMON_RULES.md) · [代码职责及上轮验收](../server/GAMEPLAY_MODULES.md)

## 本轮已确认的规则

- **试玩密码找回。** 没有可用于找回的邮箱时，有权限的运营可以手动重置玩家密码，沿用原账号和存档。[账号规则](ACCOUNTS.md) · [已验证的运营入口](../server/ACCOUNTS.md#运营重置试玩密码)
- **单个地面掉落分别拾取。** 同一种素材在一个对象里的数量一起判容量。同一击杀生成的其他对象仍可分别拾取。现有实现按素材生成对象，并按对象结算。接正式掉落表时补一场「一个对象放不下，另一个能拾取」的组合验收。[地面掉落](EXPLORATION_REWARDS.md#怪物掉落) · [生成](../../server/game/exploration/guard_rewards.go#L183) · [拾取](../../server/game/exploration/loot_store.go#L229)
- **任务节点扣除道具与推进同一事务。** 主动重开后继续认可已交付的唯一道具。PostgreSQL 回归覆盖中途交付回滚、原节点重试、从头重走时既有进度检查及可重复材料的再次扣减。[任务道具规则](QUESTS.md#任务与参与) · [道具回归](../../server/game/shop_quest_items_postgres_test.go)
- **本世界秘境邀请按接收者互斥，答复期 20 秒。** 接受、拒绝或到期释放待答状态。PostgreSQL 回归覆盖并发邀请、同键重试、拒绝与到期后再邀、过期请求拒绝。三维 GNS 用例覆盖本世界组队、原席重连和回程。[组队规则](DUNGEONS.md#组队准备与开场) · [邀请回归](../../server/game/dungeon_invite_postgres_test.go) · [三维联测](../../server/game/native/spatial_dungeon_windows_test.go)
- **可能卡住的谜题可复位。** 复位恢复可解状态，保留已经提交的永久解锁和领取结果。现有开启和投影逻辑待补复位操作。[谜题与复位](WORLDS.md#谜题与复位)
- **活动成就可以设开放门槛。** 玩家同时符合门槛和开放时段时才计入活动行为。已达成者沿用活动结束后仍可领奖的规则。[成就](OBJECTIVES.md#成就) · [等级门槛验收](../../server/game/player_achievements_postgres_test.go)
- **邮件有标题、正文和物品附件。** 运营补偿带说明，自动溢出按来源使用模板，附件沿用整封领取。[游戏内邮件](MAIL.md) · [发放及归档](../server/INVENTORY.md#发放与恢复)
- **首发食物使用共用 Buff 系统。** 食物可以提供一次性或限时效果。太阳煎蛋在大世界允许战斗中复活队伍成员，并给目标角色施加三分钟的食物复活限制。已提供食物使用和限时 Buff 查询接口。扣减、复活和限制共用事务，过图和重登沿用同一到期时间。[食物与 Buff](FOOD.md)

## 仍需确定的规则

| 优先级和场景 | 目前的行为 | 建议的首发边界 |
| --- | --- | --- |
| 按首发内容决定 · 谜题的顺序与联动 | 可能卡住的谜题必须可复位。首发的具体谜题是否要求严格顺序或多名玩家同时交互仍取决于内容。 | 普通主世界谜题优先让单人可以完成，联机时由获准玩家分工。必须多人同时操作的玩法可由专门的联机关卡定义。[谜题与复位](WORLDS.md#谜题与复位) |

## 已有口径和发行缺口

- **首发转访已经确定。** 主世界到主世界允许从一个访客世界直接转到另一个，最后回自己的首次出发位置。之前的正文把转访放在家园以后，已按确认记录和双宿主用例厘清。[来访正文](WORLD_VISITS.md#离场与续接) · [原确认记录](REVIEW.md#主世界之间的来访) · [验收记录](../server/REVIEW_ACCEPTANCE.md#世界来访)
- **时间默认值可直接对齐。** 新号按建号时的自然上限取得体力。秘境每日额度用 UTC 零点重置，每周用 UTC 周一零点，活动额度按本轮开期。实现按成功领取的时点计入对应额度，入场也核对当时可用额度。若希望在重置前取得的资格占旧一期，再改这一条并补跨零点验收。[体力初始化](../../server/game/stamina/stamina.go#L218) · [重置配置](../server/CONFIGURATION.md#活动与特殊玩法入口) · [秘境领取](../../server/game/dungeons/rewards.go#L124)
- **三维首发的地图组合还需冻结。** 仓库 `config.launch.json` 的入场验收实际通过的是平面 `expedition`、`forest-chamber` 与 `forest-trial`。三维房间、飞行和多层已有单项及联机证据。正式三维主图、附图及首发秘境需要一份同版配置和客户端产物，才能验收第一站、流送、跨图和权限。目标公网机器的八人同世界与多房混合验收也属于发行阶段。[首发模板](../../server/configs/config.launch.json) · [地图定义](../../server/game/exploration/layouts.json) · [首发入口用例](../../server/game/native/launch_config_windows_test.go) · [发行验收](../server/FIRST_RELEASE.md#发行验收)

## 模块验收状态

「可收口」指已确认的首发服务端流程有实际验收证据，本轮未发现阻塞该范围的问题。按此标准，账号与会话、玩家资料卡、好友、玩家与世界等级、常用配队、游戏内邮件、领奖体力共七个模块可收口。背包的库存与发放、成就的进度与领取也可分别收口。正式客户端和目标部署仍参加发行验收。

本次在独立 PostgreSQL 和生产 GNS 宿主上复跑 22 个顶层用例，全部实际通过。覆盖账号开通和重置、资料卡、好友、等级、配队、库存和邮件、体力、活动成就、任务进度补投、20 秒秘境邀请、任务与秘境准入互斥、三维双人秘境、双宿主来访、Boss 和两种近战命中。首发模板入场用例通过的是平面地图组合。表中另保留相关流程的历史验收证据。[上轮记录](../server/GAMEPLAY_MODULES.md#本轮验收记录) · [首发模板入场](../../server/game/native/launch_config_windows_test.go)

| 模块 | 状态 | 已有证据与剩余边界 |
| --- | --- | --- |
| 账号与会话 | 试玩服务端可收口 | 运营用户名开通、唯一存档、手动重置及邮箱重置码、删号清理和原席接管已验证。真实邮件投递随选用的 SMTP 环境验收。[运营开通和重置](../../server/platform/backend/operator_account_provision_postgres_test.go) · [删号](../../server/platform/backend/operator_account_deletion_postgres_test.go) · [换设备](../../server/game/native/authority_failover_windows_test.go) |
| 场景、续玩与来访 | 已验证主链路 · 待发行联测 | 续玩、厅内拒绝、申请与直入、换设备、访客回程和跨图复活均有真实入口证据。本次复跑双宿主来访通过。正式地图与客户端上的连续转访、八人分散和宿主强停还需一起验收。[来访与强停回归](../../server/game/native/world_visit_moves_windows_test.go) · [跨图复活](../../server/game/native/world_revival_windows_test.go) |
| 玩家资料卡 | 可收口 | 默认头像与背景、生日和展示位、公开读取、改名受控与重试已有回归。角色正式属性字段随角色内容验收。[资料卡回归](../../server/game/player_profiles_postgres_test.go) |
| 好友 | 可收口 | 5 级解锁、待申请拒绝、真实进房在线、秘境内解除限制、解除后好友直入资格撤销已有回归。[社交规则回归](../../server/game/player_social_postgres_test.go) · [好友来访权限撤销](../../server/platform/backend/personal_world_visits_postgres_test.go) |
| 玩家与世界等级 | 可收口 | 等级门槛、世界档位和冷却、对局首击锁定及经验溢出随奖励同事务已有回归。数值和平衡按实际怪物及掉落表验收。[等级和整份奖励](../../server/game/player_world_level_postgres_test.go) · [权威参战档位](../../server/game/native/world_combat_windows_test.go) |
| 角色养成 | 已有回归 · 继续定义 | 等级与突破、重复获取、技能升级、好感的已定部分有证据，角色内容继续设计。[养成回归](../../server/game/growth_postgres_test.go) · [好感回归](../../server/game/character_affinity_postgres_test.go) |
| 角色装备 | 已有回归 · 继续定义 | 基本穿戴、装备共享、销毁及属性结算已有回归，实际装备和效果表继续设计。[装备回归](../../server/game/growth_equipment_postgres_test.go) |
| 常用配队 | 可收口 | 八套、启用、存活换人、同一角色装备共享、旧快照写入保护均有回归。秘境并行准备属于秘境准入。[配队回归](../../server/game/formation_lineups_postgres_test.go) · [实战和过图](../../server/game/native/spatial_campaign_windows_test.go) |
| 实时战斗与角色生命 | 已验证近战命中与食物复活 | 固定范围、武器扫掠、信标复活、换人后的出招归属和回放去重有回归。食物复活已覆盖道具与状态回滚、过图及重登。正式技能、手感及目标公网时延继续设计及联调。[战斗规则](COMBAT.md) · [扫掠验收](../../server/game/native/spatial_strike_test.go) · [食物与 Buff](FOOD.md) |
| 世界、地图与探索 | 已验证 Boss 领奖 · 待谜题复位 | 机关持久化、采集竞争、宝箱、地面拾取、Boss 的参战保留、三维距离和发奖有回归。Boss 首次兑换拒绝阵亡、隔层和隔墙，读取已提交回执沿用原结果。Boss 领奖点开放 60 秒，全员领完或到期后等待 10 秒刷新。正式地图和跨区块热点待验收。[地图机关回归](../../server/game/world_object_store_postgres_test.go) · [Boss 联测](../../server/game/native/world_boss_windows_test.go) · [交互差异](../server/REQUIREMENTS_GAPS.md#规则确认后的实现差异) |
| 任务 | 已验证主链路与活动互斥 | 接取与参与、主线续播、任务秘境、并发战果、进度补投和奖励有回归。主线、限制型支线和秘境落实先进入者优先。主动重开后的唯一道具交付有真实回归，首条正式剧情随内容验收。[活动名额回归](../../server/game/activity_admission_postgres_test.go) · [任务场景 GNS](../../server/game/native/spatial_dungeon_windows_test.go) |
| 秘境 | 已验证邀请、活动互斥和三维双人回程 | 20 秒邀请与准备分别计时。现有单人、多人、公开匹配、晚入场和原席续接联测通过。正式地图、跨额度周期的组合场景随内容验收。[邀请回归](../../server/game/dungeon_invite_postgres_test.go) · [三维双人](../../server/game/native/spatial_dungeon_windows_test.go) · [公开匹配和回程](../../server/game/native/dungeon_lifecycle_windows_test.go) |
| 成就与通行证目标 | 成就可收口 · 通行证随活动 | 授权事件去重、永久目标、时段、事件发生时的等级门槛、三个状态、领取和归档有回归。通行证赛季和奖励继续设计。[被动统计](../../server/game/player_objectives_postgres_test.go) · [成就验收](../../server/game/player_achievements_postgres_test.go) |
| 背包 | 库存、发放和食物扣减有回归 | 账号共享、分类和容量、唯一物品、货币、整份入包及溢出交付回滚已验证。食物扣减与角色效果同事务提交。[背包与邮件回归](../../server/game/inventory_postgres_test.go) · [食物](FOOD.md) |
| 游戏内邮件 | 可收口 | 来源模板、运营寄送、标题与正文、分封、归档恢复、整封领取、空间不足、并发与删除均有回归。[背包与邮件回归](../../server/game/inventory_postgres_test.go) · [运营资产回归](../../server/platform/backend/economy_postgres_test.go) |
| 领奖体力 | 可收口 | 时间补算、阶段变更、自然上限、道具重试及同 Boss/秘境奖励的扣费回滚已有回归。[恢复算法](../../server/game/stamina/stamina_test.go) · [道具接口](../../server/game/player_stamina_test.go) · [秘境领奖](../../server/game/dungeon_rewards_postgres_test.go) |
| 商城 | 已有回归 · 继续定义 | 余额、发奖、邮件及幂等的兑换机制有证据，选品、币种来源、价格和开放安排继续设计。[商城回归](../../server/game/shop_quest_items_postgres_test.go) |
| 家园 | 后续开放 | 好友访问、家具编辑与撤权、回收转赠和冷却有回归。直接续进家园、上线内容以及联机表现随家园开放验证。[家园规则](HOME.md) · [家园 GNS](../../server/game/native/world_lifecycle_windows_test.go) |

## 已确认的规则合并

1. **最先成功进入的玩法保留活动名额。** 主线、限制活动的任务和普通秘境共用这个规则。被另一项占用时，玩家可以按其玩法规则退出或放弃后再进入。任务要求的专属秘境沿用任务的名额。并发准入和三维双人续接已通过。[阶段与权限](COMMON_RULES.md#一次只参加一项限制活动的玩法) · [活动回归](../../server/game/activity_admission_postgres_test.go)
2. **分别在关键事件和领奖点开放时确定资格与期限。** Boss 以击杀确定名单，秘境以通关确定名单。Boss 奖励点首次开放后最多保留 60 秒，普通秘境保留三分钟。两者按对应的条件领取和兑换。[资格和结算](COMMON_RULES.md#领奖资格与结算) · [Boss 时钟](../../server/game/exploration/boss_store.go#L34) · [秘境时钟](../../server/game/dungeons/results.go#L132)
3. **用同一份回程和状态保留规则。** 先查原场能否续接，再决定目标世界和落点，最后应用已有的状态保留或复活规则。来访结束和秘境退场各自使用已保存的出发处或入场前安全点。服务端现有场景模块共用交接和回执。[回程与复活](COMMON_RULES.md#回程与复活) · [场景模块](../server/GAMEPLAY_MODULES.md#跨模块用例)
4. **Boss 按实际参战者保留战斗。** 同一次遭遇仍有在线、存活玩家参战时保留血量和强度。房主和访客重进使用同一判定。已生成的个人奖励点各自保留资格和期限。双人三维联测覆盖原席断线续接、传送和最后一名参战者离场。[Boss 规则](EXPLORATION_REWARDS.md#大世界-boss-领奖) · [双人联测](../../server/game/native/world_boss_windows_test.go)
5. **分别判断领受资格和当前交互。** Boss 和秘境首次兑换共用存活、空间、范围和场景可达性规则。Boss 奖励确认后直发背包，只有主世界普通怪产生地面素材。领取成功后，当前有效席位可以重读回执。[交互规则](COMMON_RULES.md#成功结算) · [Boss 兑换回归](../../server/game/world_boss_rewards_postgres_test.go)
6. **限时答复和入场准备分别管理。** 来访审批和本世界秘境邀请共用 20 秒答复窗，各自占用接收者的一条待答名额。接受、拒绝和到期释放名额。获准或接受以后再走各自的入场或准备阶段。[限时答复](COMMON_RULES.md#限时答复)
7. **重开恢复可重试状态，已提交结果继续生效。** 主线已认可一次性道具交付，Boss 重开保留领取资格、期限、回执和下一次刷新时刻。已确认的谜题复位沿用同一规则，机关允许重新关闭时，交互和过门需要核对当前机关状态。[共用保留规则](COMMON_RULES.md#数据归属与保留) · [谜题复位](WORLDS.md#谜题与复位)

待补的服务端实现和验收见[最新差异](../server/REQUIREMENTS_GAPS.md#规则确认后的实现差异)。

## 待合并的服务端规则

以 `0e8acb5` 的现行需求、玩家入口和负责判定或写入的源码为准。有两条以上现有路径重复承担同一条已确认的规则，且收拢后可用现有玩法场景验收的，列为实施项。本节的证据来自静态核对，验收条件用于后续实现。首发的服务端差异和待定内容见[核对清单](../server/REQUIREMENTS_GAPS.md#规则确认后的实现差异)。

| 条目 | 共用判定或用例 | 验收条件 |
| --- | --- | --- |
| 01 主世界归属与独处 | 主线、等级突破及改档共用主世界归属和无访客检查。主线与突破检查当前世界，改档检查这次涉及的所有主世界。既有席位查询已涵盖当前访问范围内的附属地图、预留和仍可接回的席位。进入主线后暂停野外来访，由主线负责。[主线](../../server/game/main_quest.go#L16) · [突破与改档](../../server/game/player_world_level.go#L47) · [地图归属](../../server/game/scene/landing.go#L121) · [访客席位](../../server/platform/services/rooms/directory/authority_seats.go#L153) | 附属地图的有效访客席位能阻止相应操作，席位结束后可以重试。并发时先提交的野外来访席位阻止主线开始，先提交的主线开始阻止野外来访。家园按自己的访问档位开放。 |
| 02 地图点位交互 | 扩展 Boss 和秘境已用的点位检查，让采集、宝箱、机关、任务的主动交互及适用的传送入口共用存活、空间、范围和通路判定。调用方提供当前角色观测、地图和机关状态，各玩法仍负责角色权限、前置条件和奖励。过门使用最终位姿核对，区域到达目标按区域条件完成。[共用入口](../../server/game/exploration_interaction.go#L17) · [采集和宝箱](../../server/game/exploration_collections.go#L104) · [机关](../../server/game/world_objects.go) · [任务](../../server/game/quest_http.go#L668) · [传送](../../server/game/exploration_rooms.go#L108) | 同空间附近可以交互，隔层、越界、隔墙及关闭的门按各点位配置拒绝。已有成功回执可重读。机关允许复位时，交互与过门依据当前机关修订。 |
| 03 Boss 与秘境兑换 | 两边各自编排体力扣减、库存或货币扣费及奖励交付。共用兑换命令接收已授权的资产写入口和原事务，形成一次交付。Boss 的最后一人领取与刷新时刻由探索更新；秘境额度和领奖回执由秘境更新。商城的 `uint64` 扣款有独立入口。[Boss](../../server/game/exploration/boss_store.go#L139) · [秘境](../../server/game/dungeons/rewards.go#L122) · [商城扣款](../../server/platform/services/economy/assets/debit_currency.go#L7) | 覆盖免费、混合费用、体力或库存不足、溢出邮寄、重复及并发领取。任何一步失败时，费用、交付、领取次数和刷新时刻一起回滚。 |
| 04 开放时段 | 成就、秘境和商城共用开始时刻有效、截止时刻起结束的判定，并统一配置时间段的基本校验。成就以行为发生时间为准，秘境以对应入场决策时间为准，商城以兑换时点为准。成就已达成的领取权、秘境已确认入场的加载与清场期限由各自玩法处理。[成就](../../server/game/objectives/catalog.go#L132) · [秘境](../../server/game/dungeons/rules.go#L38) · [商城](../../server/game/shop/shop.go#L98) | 同一组回归覆盖恰好开始、恰好结束和各入口允许的无时间边界配置。活动按发生时间补记迟到的有效成就事件，截止前确认的秘境按规定继续。 |
| 05 限时答复 | 来访审批的 20 秒写在平台 SQL，秘境邀请的 20 秒写在游戏建表默认值。将期限设为一份玩法规则，创建时传给各自存储命令，以数据库时间确定截止。来访按房主占名额，秘境按受邀者占名额。入场许可和秘境准备各有自己的时钟。[来访建请求](../../server/platform/services/rooms/admission/visit_requests.go#L60) · [秘境建邀请](../../server/game/dungeons/parties.go#L194) · [邀请默认值](../../server/game/migrations/00001_initial.sql#L285) | 并发只占一份同类名额，已有请求的重试沿用原期限。接受、拒绝或到期后可建立下一条。同一账号可分别参与符合条件的来访审批、秘境待答复。 |
| 06 升级结算 | 角色、光锥和圣物已经共用经验换算、逐级金币与找零算法。角色和装备入口仍分别决定能否至少升一级、如何拿到最终金币和找零。将这些结果收成一份升级计算，到账与写入沿用各领域的事务。角色成功升级回血，装备入口处理被消耗的实例、槽位和属性变化。[角色](../../server/game/growth.go#L544) · [装备](../../server/game/growth_equipment.go#L331) · [已有计算](../../server/game/leveling/levels.go#L78) | 无法升级时保留材料和金币。核对跨级收费、保留经验、突破上限、向下找零和退还失败回滚。验证角色回血及装备生命上限变化分别使用各自规则。 |
| 07 编队生命与操作时机 | 入场恢复、平面房和三维房各自遍历队伍找下一个存活角色。共用按编队顺序寻找的规则和操作资格，由房间把候选结果应用到实际身体。脱战修改的几条入口可共用战斗状态和动作门槛，换人、编队调整、养成与食物各走自己的限制。当前操控、退场受击、试用角色和场景阵亡结果都由对应玩法裁决。[入场时换人](../../server/game/formation_admission.go#L56) · [平面换人](../../server/game/native/formation_expedition.go#L246) · [三维换人](../../server/game/native/spatial_formation.go#L150) · [养成门槛](../../server/game/native/character_growth.go#L12) | 核对跳过倒下成员、绕回队首、全队倒下与仍在退场的身体。用同一套动作场景检查战斗中切人、拒绝改队或养成，以及允许使用太阳煎蛋。 |
| 08 已提交状态的房间补投 | 任务和角色各自扫描待应用状态、尝试送达、按目标修订和宿主确认。复用现有周期任务，收拢选取和补投确认流程。领域负责版本、应用和退场动作。过图复制生命值前应用相关待送达结果。当前改出战名单先向房间确认，再写存档，应一并核对这条入口的事务失败结果。[任务补投](../../server/game/quest_room_projection.go#L53) · [角色补投](../../server/game/formation_projection.go#L57) · [改出战名单](../../server/game/formation_http.go#L86) | 注入持久化成功、首次通知失败、修订继续前进和宿主替换。旧通知不能确认更新版本，补发不能多扣道具。过图带上已确认的角色生命。另模拟改配队时房间接受、持久化失败，检查房间与存档最终收敛。 |

有请求键的写入沿用共用回执口径。调用方确认身份、作用域和参数。同键同参返回原结果，同键异参拒绝。进度、相关资产、领域结果和成功回执在原事务提交。发生失败时检查事务回滚，已提交后的通知失败检查补投。[玩法回执](../../server/game/action_receipts_postgres_test.go) · [食物回执](../../server/game/food_postgres_test.go) · [资产交付](../../server/platform/services/economy/assets/delivery.go)

### 逐模块核对

| 领域 | 已共用的规则及本轮发现 |
| --- | --- |
| 账号与会话、玩家资料卡、好友 | 运营开通复用玩家初始化钩子，公开和本人角色详情复用角色描述，好友和来访共用联网解锁等级及平台关系。来访收到申请的规则见 05，当前账号授权沿用平台写入口。[装配](../../server/cmd/astra/main.go) · [角色展示](../../server/game/player_profiles.go#L34) · [联网解锁](../../server/game/player_social.go#L23) |
| 场景、续玩与来访 | 场景模块已有世界落点、过图抵达确认及换设备重绑。来访、秘境与复活按各自原因确定落点。独处门槛与待答复见 01、05。[落点](../../server/game/scene/landing.go) · [抵达与接管](../../server/game/scene/arrival.go) |
| 玩家与世界等级、角色养成、角色装备 | 统一发玩家经验及处理满级溢出，角色和光锥共用突破门槛。配装展示与战斗入场共用角色属性计算。尚可收独处检查、升级结算与战斗内操作门槛，见 01、06、07。[等级](../../server/game/player_world_level.go) · [成长](../../server/game/growth.go) · [角色计算](../../server/game/growth_rules.go) |
| 常用配队、实时战斗与角色生命 | 常用与秘境队伍加载自有角色使用同一个属性入口，食物与养成共用阵容修订及投递。可继续收存活次序、脱战门槛及房间补投，见 07、08。[入场与自有角色](../../server/game/formation_admission.go) · [角色投递](../../server/game/formation_projection.go) |
| 世界、地图与探索 | 普通怪素材与 Boss 奖励使用同一次击杀的主世界名单，场景采集和地面拾取已共用整份库存入账，不同玩法各自保存成功状态。点位、兑换和独处见 01、02、03。[战果名单](../../server/game/exploration/guard_rewards.go) · [采集](../../server/game/exploration_collections.go) · [拾取](../../server/game/exploration/loot_store.go#L229) |
| 任务、秘境 | 已共用限制活动名额、秘境入场核对、队伍解析和任务秘境的挑战结果。点位、兑换、排期、答复和房间补投见 02、03、04、05、08，主线与突破见 01。[活动名额](../../server/game/activity_admission.go) · [秘境准入](../../server/game/dungeon_access.go) · [秘境编队](../../server/game/dungeon_lineups.go) |
| 成就与通行证目标 | 权威事件共用持久计数和去重，击杀结果已经交给任务、好感与成就按各自资格计算。已定的开放时段可收为 04，通行证赛季与奖励随活动定义。[击杀处理](../../server/game/quest_defeats.go) · [统计](../../server/game/objectives/statistics.go) |
| 背包、邮件、领奖体力、商城 | 库存、流水、整份奖励、溢出邮件及附件领取已有共同资产实现，Boss 和秘境使用同一账号体力。重复集中在可组合的兑换结算和开放时间，见 03、04。[资产交付](../../server/platform/services/economy/assets/delivery.go) · [体力](../../server/game/stamina/stamina.go) · [商城](../../server/game/shop/shop.go) |
| 家园 | 沿用场景来访、资产、好感经验和已解锁资料的接口。家具来源及来访结束时的转赠由家园维护。复用点位检查时用家园自己的交互条件，开放按已确认的版本计划。[家园](HOME.md) · [家具](../../server/game/home/furniture.go) |
