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
- **首发食物使用共用 Buff 系统。** 食物可以提供一次性或限时效果。太阳煎蛋在大世界允许战斗中复活队伍成员，并给目标角色施加三分钟的食物复活限制。食物使用与效果接入待实现。[食物与 Buff](FOOD.md)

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
| 实时战斗与角色生命 | 已验证两种近战命中 · 待食物效果接入 | 固定范围、武器扫掠、信标复活、换人后的出招归属和回放去重有回归。正式技能、手感及目标公网时延继续设计及联调。[战斗规则](COMBAT.md) · [扫掠验收](../../server/game/native/spatial_strike_test.go) · [食物与 Buff](FOOD.md) |
| 世界、地图与探索 | 有明确缺口 · 谜题复位和领奖交互 | 机关持久化、采集竞争、宝箱、地面拾取、Boss 的参战保留、三维距离和发奖有回归。本轮用零血量的角色观测值在真实 PostgreSQL 复现 Boss 首次兑换成功。正式地图和跨区块热点待验收。[地图机关回归](../../server/game/world_object_store_postgres_test.go) · [Boss 联测](../../server/game/native/world_boss_windows_test.go) · [交互差异](../server/REQUIREMENTS_GAPS.md#规则确认后的实现差异) |
| 任务 | 已验证主链路与活动互斥 | 接取与参与、主线续播、任务秘境、并发战果、进度补投和奖励有回归。主线、限制型支线和秘境落实先进入者优先。主动重开后的唯一道具交付有真实回归，首条正式剧情随内容验收。[活动名额回归](../../server/game/activity_admission_postgres_test.go) · [任务场景 GNS](../../server/game/native/spatial_dungeon_windows_test.go) |
| 秘境 | 已验证邀请、活动互斥和三维双人回程 | 20 秒邀请与准备分别计时。现有单人、多人、公开匹配、晚入场和原席续接联测通过。正式地图、跨额度周期的组合场景随内容验收。[邀请回归](../../server/game/dungeon_invite_postgres_test.go) · [三维双人](../../server/game/native/spatial_dungeon_windows_test.go) · [公开匹配和回程](../../server/game/native/dungeon_lifecycle_windows_test.go) |
| 成就与通行证目标 | 成就可收口 · 通行证随活动 | 授权事件去重、永久目标、时段、事件发生时的等级门槛、三个状态、领取和归档有回归。通行证赛季和奖励继续设计。[被动统计](../../server/game/player_objectives_postgres_test.go) · [成就验收](../../server/game/player_achievements_postgres_test.go) |
| 背包 | 库存和发放可收口 · 待食物消费结算 | 账号共享、分类和容量、唯一物品、货币、整份入包及溢出交付回滚已验证。食物消费需和角色效果一同提交。[背包与邮件回归](../../server/game/inventory_postgres_test.go) · [食物](FOOD.md) |
| 游戏内邮件 | 可收口 | 来源模板、运营寄送、标题与正文、分封、归档恢复、整封领取、空间不足、并发与删除均有回归。[背包与邮件回归](../../server/game/inventory_postgres_test.go) · [运营资产回归](../../server/platform/backend/economy_postgres_test.go) |
| 领奖体力 | 可收口 | 时间补算、阶段变更、自然上限、道具重试及同 Boss/秘境奖励的扣费回滚已有回归。[恢复算法](../../server/game/stamina/stamina_test.go) · [道具接口](../../server/game/player_stamina_test.go) · [秘境领奖](../../server/game/dungeon_rewards_postgres_test.go) |
| 商城 | 已有回归 · 继续定义 | 余额、发奖、邮件及幂等的兑换机制有证据，选品、币种来源、价格和开放安排继续设计。[商城回归](../../server/game/shop_quest_items_postgres_test.go) |
| 家园 | 后续开放 | 好友访问、家具编辑与撤权、回收转赠和冷却有回归。直接续进家园、上线内容以及联机表现随家园开放验证。[家园规则](HOME.md) · [家园 GNS](../../server/game/native/world_lifecycle_windows_test.go) |

## 已确认的规则合并

1. **最先成功进入的玩法保留活动名额。** 主线、限制活动的任务和普通秘境共用这个规则。被另一项占用时，玩家可以按其玩法规则退出或放弃后再进入。任务要求的专属秘境沿用任务的名额。并发准入和三维双人续接已通过。[阶段与权限](COMMON_RULES.md#一次只参加一项限制活动的玩法) · [活动回归](../../server/game/activity_admission_postgres_test.go)
2. **分别在关键事件和领奖点开放时确定资格与期限。** Boss 以击杀确定名单，秘境以通关确定名单。两者从奖励点首次开放起计三分钟，发放按对应的领取和兑换规则结算。[资格和结算](COMMON_RULES.md#领奖资格与结算) · [Boss 时钟](../../server/game/exploration/boss_store.go#L34) · [秘境时钟](../../server/game/dungeons/results.go#L132)
3. **用同一份回程和状态保留规则。** 先查原场能否续接，再决定目标世界和落点，最后应用已有的状态保留或复活规则。来访结束和秘境退场各自使用已保存的出发处或入场前安全点。服务端现有场景模块共用交接和回执。[回程与复活](COMMON_RULES.md#回程与复活) · [场景模块](../server/GAMEPLAY_MODULES.md#跨模块用例)
4. **Boss 按实际参战者保留战斗。** 同一次遭遇仍有在线、存活玩家参战时保留血量和强度。房主和访客重进使用同一判定。已生成的个人奖励点各自保留资格和期限。双人三维联测覆盖原席断线续接、传送和最后一名参战者离场。[Boss 规则](EXPLORATION_REWARDS.md#大世界-boss-领奖) · [双人联测](../../server/game/native/world_boss_windows_test.go)
5. **Boss 和秘境的领奖点共用三维交互范围规则。** 确认兑换时核对角色所在空间和当前位置。普通地面素材沿用现有交互和资格规则。回归覆盖离得太远、隔层、世界重开和同一资格的成功回执。[交互规则](COMMON_RULES.md#成功结算) · [Boss 兑换入口](../../server/game/world_boss_rewards.go#L31) · [秘境奖励入口](../../server/game/dungeon_rewards.go#L28)

待补的服务端实现和验收见[最新差异](../server/REQUIREMENTS_GAPS.md#规则确认后的实现差异)。

## 可以继续合并的规则

1. **把受领奖励和当下交互作为两次判定。** 击杀或通关固定受领资格。首次领取时再检查本场是否可操作、玩家是否有可操作角色、所在空间与可达范围。读取已提交的回执沿用该次结果。秘境奖励点已检查角色可操作性和可达性，Boss 领取结算只核对空间和距离。本次用零血量观测值走真实 PostgreSQL 结算，成功扣费并领取，验收还需覆盖联机中真实的整队阵亡。普通掉落的范围提示目前由客户端负责，服务端领取不检查距离。建议首发也由服务端核对拾取距离与同空间，再确认是否对各类地面拾取要求地图声明的交互遮挡。[秘境领奖](../../server/game/dungeon_rewards.go#L34) · [Boss 领取](../../server/game/exploration/boss_store.go#L124) · [掉落领取](../../server/game/exploration/loot_store.go#L229)
2. **把限时待答复与获准后的阶段分开。** 来访审批和本世界秘境邀请都按 20 秒待答规则处理。来访占用房主的一条待审批名额，秘境占用受邀者的一条待答复名额。审批通过后仍需完成入场，接受秘境邀请后仍需完成准备。可共用待答、接受、拒绝和过期的表达。好友直入继续依照已有好友授权，秘境活动名额在实际加入准备或获准入场时占用。[来访审批](../../server/platform/services/rooms/admission/visit_requests.go#L62) · [秘境邀请](../../server/game/dungeons/parties.go#L194) · [活动名额](COMMON_RULES.md#一次只参加一项限制活动的玩法)
3. **重开恢复当前流程，已提交的持久结果继续生效。** 主线重走已认可唯一道具交付，Boss 重开也已保留击败与兑换结果。谜题复位可沿用这个口径，只还原本谜题的可重试状态。支持门重新关闭后，相关交互和过门提交时要核对当前机关修订。现有交互路径会缓存一份只能打开的门状态，加入复位后也要对已关的门重新判定。[任务道具回归](../../server/game/shop_quest_items_postgres_test.go) · [谜题复位](WORLDS.md#谜题与复位) · [当前交互判定](../../server/game/exploration_interaction.go#L15)
