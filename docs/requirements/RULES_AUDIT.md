# 首发玩法规则与验收复核

复核基于服务端提交 `afd38c9`。复杂度偏高，主要集中在跨场景操作。同样一次退出，如果玩家在自己世界、在别人世界来访、从来访世界进了秘境，服务端需要按不同的资格和落点返回，同时保住已提交的进度与奖励。账号、资料卡、日常体力和背包的规则相对集中。本文按已对齐的 17 个首发模块及后续家园核对，普通秘境按已有规则复核，运营活动、通行证、战斗、角色、装备、家园和商城的进一步设计沿用各自专题。[玩法索引](README.md) · [共用规则](COMMON_RULES.md) · [代码职责及上轮验收](../server/GAMEPLAY_MODULES.md)

## 仍需确定的规则

| 优先级和场景 | 目前的行为 | 建议的首发边界 |
| --- | --- | --- |
| 先定 · 无已验证邮箱的试玩账号忘记密码 | 试玩由运营发号，邮箱可以留空。玩家自助找回要求已验证邮箱和可用的邮件投递。后台签发的人工重置码适用于运营人员。没有邮箱的试玩账号如何保住原存档并恢复访问，玩法需求尚未确定。 | 如果试玩存档需要保留，允许有权限的运营核对原发号记录后给该玩家签发一次性重置码。兑换后撤销原凭据及会话，沿用同一账号和存档。也可以把试玩账户的找回范围在发号时写清楚。[账号需求](ACCOUNTS.md) · [玩家邮箱重置](../../server/platform/services/identity/password_reset.go#L22) · [运营重置资格](../../server/platform/services/identity/operator_password.go#L136) |
| 先定 · 普通怪同时掉多种素材 | 同一世界有资格的玩家共用这次击杀的抽取清单，每人分到自己的掉落。实现为每种素材生成独立对象和拾取回执。「装不下整份」在规则里还可能被理解成本次击杀的全部素材。 | 以单个地面对象为拾取单位，比如「兽骨 ×3」整组入包。装不下的对象留在原地，同一击杀的别种素材仍可拾取。用一满一空的两个素材验证。任务、宝箱、兑换等整份直发继续按直发规则处理。[掉落规则](EXPLORATION_REWARDS.md#怪物掉落) · [生成和拾取](../../server/game/exploration/guard_rewards.go#L183) |
| 先定 · 任务重开时已花掉的道具 | 任务节点允许消耗唯一任务物品。主动退出主线可重开，支线可以按配置放弃。任务重置和放弃当前不返还已经提交的道具消耗。如果配置让一次性道具在途中消耗，重新接任务时可能没有出处。该组合尚无发布内容验收。 | 已提交的消耗照常保留。可重开的中间节点只检查唯一物品，或消耗能再次获得的材料。在最终交付或明确不可逆的节点消耗唯一物品。验收消费过道具之后退出、重接和完成。[任务规则](QUESTS.md#任务与参与) · [道具扣减](../../server/game/quests/items.go#L60) · [任务重开](../../server/game/quests/progress.go#L28) |
| 先定 · 秘境邀请、准备和排队叠加 | 已定义了单个队伍的准备、开始和超时。接受本世界邀请和进入公开匹配分别校验资格。源码没有共用的跨队准备互斥，尚未跑两条路线同时争用同一玩家的联测。 | 本世界接受邀请后，占用一份主动挑战准备名额。已经在准备的玩家要先退出再选另一场。未接受邀请只作提示。房主在开场前离开时，由同一准备会话给出取消或超时的明确结果。验证两份邀请、本世界准备与公开匹配并发。[秘境准备](DUNGEONS.md#组队准备与开场) · [邀请接受](../../server/game/dungeon_parties.go#L59) · [公开匹配准入](../../server/game/dungeon_access.go#L25) |
| 按首发内容决定 · 共享世界解谜 | 一次激活的开关、门、怪物与宝箱前置及保存已有实现。主世界机关分别保存激活状态。策划还需确定首发谜题是否含顺序、开关复位、限时或多人同时按住，以及离开后保留哪些步骤。 | 先为首发谜题列出实际需要的几种变化。若只是多个条件解开一个门，用独立可保存的开关和条件表达。只有需要顺序、复位或多人协同时，再定义对应的成功、失败和持久步骤。[世界地图](WORLDS.md#持久与临时世界) · [机关配置和持久范围](../../server/game/exploration/world_objects.go#L20) |
| 按首发内容决定 · 限时成就用什么条件 | 永久成就可以用玩家等级、已拥有角色数或行为累计。限时成就只接受发生在窗口内的事件。成就一旦达成，活动结束后仍可领。 | 首发延续限时成就按事件计数。若要限时「达到 20 级」，先决定活动前已达标的人是否直接完成，以及达成时点按首次跨过还是活动内读取。[成就规则](OBJECTIVES.md#成就) · [目录约束](../../server/game/objectives/catalog.go#L88) |
| 按首发运营需求决定 · 邮件是否承载通知 | 游戏邮件现有来源、发件时间、附件、期限和分页。过期附件失效，保留的空信可删除。游戏邮件没有面向玩家的主题或正文。 | 确定首版补偿是否需要说明、能否发送纯文字邮件，以及过期空信保留多久。现有附件交付可直接用于补偿与溢出。[邮件规则](MAIL.md) · [邮件记录](../../server/platform/services/economy/assets/mail.go#L19) |
| 按首发物品决定 · 食物如何使用 | 食物的分类、数量与格数已定义。体力道具有独立使用入口，普通食物的消耗规则待定。 | 如果首发有可用食物，先定义哪些场景允许消耗、是否影响战斗和如何提示成功。如果首发食物只是库存资源，现有背包规则已足够表达。[背包规则](INVENTORY.md) · [体力道具](STAMINA.md) |

## 已有口径和发行缺口

- **首发转访已经确定。** 主世界到主世界允许从一个访客世界直接转到另一个，最后回自己的首次出发位置。之前的正文把转访放在家园以后，已按确认记录和双宿主用例厘清。[来访正文](WORLD_VISITS.md#离场与续接) · [原确认记录](REVIEW.md#主世界之间的来访) · [验收记录](../server/REVIEW_ACCEPTANCE.md#世界来访)
- **可并行统计的任务与限制场景的任务。** 当前任务入口已有「一次一个会改变活动范围、限制传送或加载专属场景的任务」的保护；主线暂停其他普通任务。普通支线可各自匹配同一个有效事件。任务新稿需要明确这一条，并对两个限制型支线的冲突写出遇到时给玩家什么选择。已记录的普通支线计数及已确认的主线续玩规则可以沿用。[任务状态选择](../../server/game/quests/catalog.go#L154) · [进入限制](../../server/game/quest_http.go#L374) · [事件过滤](../../server/game/quests/defeats.go)
- **时间默认值可直接对齐。** 新号按建号时的自然上限取得体力。秘境每日额度用 UTC 零点重置，每周用 UTC 周一零点，活动额度按本轮开期。实现按成功领取的时点计入对应额度，入场也核对当时可用额度。若希望在重置前取得的资格占旧一期，再改这一条并补跨零点验收。[体力初始化](../../server/game/stamina/stamina.go#L218) · [重置配置](../server/CONFIGURATION.md#活动与特殊玩法入口) · [秘境领取](../../server/game/dungeons/rewards.go#L124)
- **三维首发的地图组合还需冻结。** 仓库 `config.launch.json` 的入场验收实际通过的是平面 `expedition`、`forest-chamber` 与 `forest-trial`。三维房间、飞行和多层已有单项及联机证据。正式三维主图、附图及首发秘境需要一份同版配置和客户端产物，才能验收第一站、流送、跨图和权限。目标公网机器的八人同世界与多房混合验收也属于发行阶段。[首发模板](../../server/configs/config.launch.json) · [地图定义](../../server/game/exploration/layouts.json) · [首发入口用例](../../server/game/native/launch_config_windows_test.go) · [发行验收](../server/FIRST_RELEASE.md#发行验收)

## 模块验收状态

「可收口」指已确认的首发服务端流程有实际验收证据，本轮未发现需要修改的服务端问题。正式客户端和部署仍参加发行验收。复跑用独立 PostgreSQL 和生产 GNS 宿主，选定的 23 个顶层用例实际通过，包含首发模板入场。跨宿主和战斗相关条目同时引用同一生产代码提交的上一轮证据。[上轮记录](../server/GAMEPLAY_MODULES.md#本轮验收记录)

| 模块 | 状态 | 已有证据与剩余边界 |
| --- | --- | --- |
| 账号与会话 | 已验证主链路 · 待无邮箱找回规则 | 运营用户名开通、唯一存档、删号清理、邮箱重置码和原席接管已验证。无已验证邮箱的试玩账号找回需确定，真实邮件投递随选用的 SMTP 环境验收。[运营开通](../../server/platform/backend/operator_account_provision_postgres_test.go) · [删号](../../server/platform/backend/operator_account_deletion_postgres_test.go) · [换设备](../../server/game/native/authority_failover_windows_test.go) |
| 场景、续玩与来访 | 已验证主链路 · 待发行联测 | 续玩、厅内拒绝、申请与直入、换设备、访客回程和跨图复活均有真实入口证据。仍需最终地图与客户端上的连续转访、八人分散和宿主强停联合验收。对照旧夹具的房主须已入场条件。[来访与强停回归](../../server/game/native/world_visit_moves_windows_test.go) · [跨图复活](../../server/game/native/world_revival_windows_test.go) |
| 玩家资料卡 | 可收口 | 默认头像与背景、生日和展示位、公开读取、改名受控与重试已有回归。角色正式属性字段随角色内容验收。[资料卡回归](../../server/game/player_profiles_postgres_test.go) |
| 好友 | 可收口 | 5 级解锁、待申请拒绝、真实进房在线、秘境内解除限制、解除后好友直入资格撤销已有回归。[社交规则回归](../../server/game/player_social_postgres_test.go) · [好友来访权限撤销](../../server/platform/backend/personal_world_visits_postgres_test.go) |
| 玩家与世界等级 | 可收口 | 等级门槛、世界档位和冷却、对局首击锁定及经验溢出随奖励同事务已有回归。数值和平衡按实际怪物及掉落表验收。[等级和整份奖励](../../server/game/player_world_level_postgres_test.go) · [权威参战档位](../../server/game/native/world_combat_windows_test.go) |
| 角色养成 | 已有回归 · 继续定义 | 等级与突破、重复获取、技能升级、好感的已定部分有证据，角色内容继续设计。[养成回归](../../server/game/growth_postgres_test.go) · [好感回归](../../server/game/character_affinity_postgres_test.go) |
| 角色装备 | 已有回归 · 继续定义 | 基本穿戴、装备共享、销毁及属性结算已有回归，实际装备和效果表继续设计。[装备回归](../../server/game/growth_equipment_postgres_test.go) |
| 常用配队 | 可收口 | 八套、启用、存活换人、同一角色装备共享、旧快照写入保护均有回归。秘境并行准备属于秘境准入。[配队回归](../../server/game/formation_lineups_postgres_test.go) · [实战和过图](../../server/game/native/spatial_campaign_windows_test.go) |
| 实时战斗与角色生命 | 已有回归 · 继续定义 | 权威战斗和复活的现行入口有回归。正式技能、手感、目标公网时延和战斗配套内容继续设计及联调。[战斗规则](COMBAT.md) · [复活 GNS 验收](../../server/game/native/world_revival_windows_test.go) |
| 世界、地图与探索 | 待掉落和解谜定口径 · 待三维联测 | 地图和机关持久化、采集竞争、宝箱、地面拾取及 Boss 资格有回归。待定多素材拾取单位和首发谜题范围，另需实际地图、跨区块热点和首发怪物内容验收。[地图机关回归](../../server/game/world_object_store_postgres_test.go) · [采集](../../server/game/exploration_collections_postgres_test.go) · [掉落](../../server/game/exploration_loot_instance_postgres_test.go) · [Boss](../../server/game/world_boss_rewards_postgres_test.go) |
| 任务 | 已验证主链路 · 待重开规则 | 接取与参与、主线限制及续播、任务秘境、并发战果、进度补投和奖励有回归。待确认重开的道具口径、限制任务碰撞提示，并验收实际首条剧情。[任务规则回归](../../server/game/quest_rules_postgres_test.go) · [投影补投](../../server/game/quest_guard_stages_postgres_test.go) · [任务场景 GNS](../../server/game/native/spatial_dungeon_windows_test.go) |
| 秘境 | 已验证主链路 · 待组合验收 | 单人和多人、准备、接受邀请、加载、失败、通关、领奖名单及回程有回归。待决定跨队准备互斥，并验收准备阶段的房主离开、跨额周期和首发内容整场。[邀请回归](../../server/game/dungeon_invite_postgres_test.go) · [通关与兑换](../../server/game/dungeon_rewards_postgres_test.go) · [入场与回程](../../server/game/native/dungeon_lifecycle_windows_test.go) |
| 成就与通行证目标 | 成就主链路通过 · 边界待定 | 授权事件去重、永久目标、三种达成状态、领取和回滚有回归。限时状态型成就的规则及通行证赛季和奖励继续列为待定。[被动统计](../../server/game/player_objectives_postgres_test.go) · [成就领取](../../server/game/player_achievements_postgres_test.go) |
| 背包 | 可收口 | 账号共享、分类和容量、唯一物品、货币、整份入包/溢出及交付回滚已验证。地面素材对象和食物具体用途在对应规则确定。[背包与邮件回归](../../server/game/inventory_postgres_test.go) |
| 游戏内邮件 | 已定附件可收口 · 待运营范围 | 期限、分封、整封领取、空间不足、并发与删除已有证据。待定纯文字补偿说明和过期空信的产品范围。[背包与邮件回归](../../server/game/inventory_postgres_test.go) |
| 领奖体力 | 可收口 | 时间补算、阶段变更、自然上限、道具重试及同 Boss/秘境奖励的扣费回滚已有回归。[恢复算法](../../server/game/stamina/stamina_test.go) · [道具接口](../../server/game/player_stamina_test.go) · [秘境领奖](../../server/game/dungeon_rewards_postgres_test.go) |
| 商城 | 已有回归 · 继续定义 | 余额、发奖、邮件及幂等的兑换机制有证据，选品、币种来源、价格和开放安排继续设计。[商城回归](../../server/game/shop_quest_items_postgres_test.go) |
| 家园 | 后续开放 | 好友访问、家具编辑与撤权、回收转赠和冷却有回归。直接续进家园、上线内容以及联机表现随家园开放验证。[家园规则](HOME.md) · [家园 GNS](../../server/game/native/world_lifecycle_windows_test.go) |

## 可以合并或简化的规则

1. **一次只进入一项限制活动的玩法。** 普通支线可同时统计。邀请与排队保留自由活动，进入秘境准备后按现行规则限制养成和配队，入场后应用该场的战斗和退场规则。主线暂停和专属任务场景可以沿用同一个优先顺序。[任务参与](QUESTS.md#任务与参与) · [秘境开场](DUNGEONS.md#组队准备与开场)
2. **把领取的权利和发放的方式分别确定。** 击杀或通关决定名单。容量只看这次要领取的对象。现场拾取与采集放不下时保留来源，直发装不下时把整份按期限寄送。Boss 和秘境都可以考虑从奖励点首次可领起计三分钟，继续用击杀或通关时的资格，重开地图沿用原截止。现在 Boss 从击杀起计，秘境从结果可领起计，因此统一会改变慢库时的 Boss 窗口。[资格和结算](COMMON_RULES.md#领奖资格与结算) · [Boss 时钟](../../server/game/exploration/boss_store.go#L44) · [秘境时钟](../../server/game/dungeons/results.go#L132)
3. **把跨场景的状态保留表写成玩家可预期的规则。** 先查原场是否可续接，再决定目标世界和落点，最后决定保留哪些战斗状态。来访结束回第一次出发处，秘境结束回实际入场前世界的安全点，分别填进同一张表。复活和探索意外使用各自的回血与落点规则。现有的 `scene` 已共用交接和回执，可以用这张表检查新玩法的断线和回程。[回程与复活](COMMON_RULES.md#回程与复活) · [场景模块](../server/GAMEPLAY_MODULES.md#跨模块用例)
4. **建议让 Boss 依据实际参战者决定是否保留战斗。** 同一次遭遇仍有在线存活玩家在场参战时，保持它的血量和强度。现行规则中房主重新登录与房主在线离图的处理有差异。按参战者统一能让队友正在打时的结果更可预期。房主离线逾期、来访结束和已生成的个人奖励点继续走各自规则。[当前 Boss 规则](EXPLORATION_REWARDS.md#大世界-boss-领奖)
5. **当希望领奖交互有位置约束时，统一校验边界。** 当前宝箱、采集、秘境使用服务端范围校验，普通掉落和世界 Boss 采用客户端提示加服务端资格校验。若首发要求 Boss 必须实际走到奖励点，建议和秘境一样在确认操作时由服务端验三维范围。普通素材仍可沿用当前规则。一次请求核对一次当前位置，与持续移动模拟分开。[交互规则](COMMON_RULES.md#成功结算) · [Boss 兑换入口](../../server/game/world_boss_rewards.go#L31) · [秘境奖励入口](../../server/game/dungeon_rewards.go#L28)
