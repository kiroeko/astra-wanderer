# 首发玩法规则与验收复核

复核基于服务端提交 `afd38c9`。复杂度偏高，主要集中在跨场景操作。同样一次退出，如果玩家在自己世界、在别人世界来访、从来访世界进了秘境，服务端需要按不同的资格和落点返回，同时保住已提交的进度与奖励。账号、资料卡、日常体力和背包的规则相对集中。本文按已对齐的 17 个首发模块及后续家园核对，普通秘境按已有规则复核，运营活动、通行证、战斗、角色、装备、家园和商城的进一步设计沿用各自专题。[玩法索引](README.md) · [共用规则](COMMON_RULES.md) · [代码职责及上轮验收](../server/GAMEPLAY_MODULES.md)

## 本轮已确认的规则

- **试玩密码找回。** 没有可用于找回的邮箱时，有权限的运营可以手动重置玩家密码，沿用原账号和存档。现有后台重置码仅支持运营人员，需要补普通玩家的运营入口和权限验收。[账号规则](ACCOUNTS.md) · [现有重置资格](../../server/platform/services/identity/operator_password.go#L136)
- **单个地面掉落分别拾取。** 同一种素材在一个对象里的数量一起判容量。同一击杀生成的其他对象仍可分别拾取。现有实现按素材生成对象，并按对象结算。接正式掉落表时补一场「一个对象放不下，另一个能拾取」的组合验收。[地面掉落](EXPLORATION_REWARDS.md#怪物掉落) · [生成](../../server/game/exploration/guard_rewards.go#L183) · [拾取](../../server/game/exploration/loot_store.go#L229)
- **任务节点扣除道具与推进同一事务。** 包括中途消耗唯一任务道具。提交后重登沿用新节点。复跑 PostgreSQL 的 `TestPostgresQuestItemChecksConsumptionAndRetry`，覆盖中途扣减并推进、最终交付失败回滚和同节点重试。[任务道具规则](QUESTS.md#任务与参与) · [扣减和进度写入](../../server/game/quest_http.go#L590) · [回归用例](../../server/game/shop_quest_items_postgres_test.go#L148)
- **本世界秘境邀请按接收者互斥。** 玩家有有效的待答邀请时，服务端拒绝新邀请。接受、拒绝或到期释放待答状态。现有资格回归覆盖单条邀请，接收者互斥和到期后再邀仍待实现及验收。[组队规则](DUNGEONS.md#组队准备与开场) · [现有邀请入口](../../server/game/dungeon_parties.go#L59)

## 仍需确定的规则

| 优先级和场景 | 目前的行为 | 建议的首发边界 |
| --- | --- | --- |
| 先定 · 主动重开已消耗唯一道具的任务 | 主线主动退出会重置进度。可放弃的支线可能重接。已提交的道具消耗仍在，重走节点时可能已经无法再获得同一道具。 | 按玩家、任务、节点和道具保留一次性交付事实。主动重开后可从头重看剧情，再到该节点时沿用已交过唯一道具的记录。普通可再获取材料沿用该次任务的扣减规则。验收中途提交唯一物品后主动重开，再推进至交付并完成。[道具扣减](../../server/game/quests/items.go#L60) · [任务重开](../../server/game/quests/progress.go#L28) |
| 先定 · 秘境邀请的答复期限 | 待答邀请互斥已确认。接受邀请进入准备后，适用共用活动名额。 | 答复期限建议使用与来访审批相同的 20 秒。进入准备队伍后沿用准备阶段的独立期限。[来访审批](WORLD_VISITS.md) · [组队准备](DUNGEONS.md#组队准备与开场) |
| 按首发内容决定 · 共享世界解谜 | 一次激活的开关、门、怪物与宝箱前置及保存已有实现，主世界机关分别保存激活状态。 | 首发主世界先用任意顺序、可独立保存的机关步骤。单人可以做完，联机时可由获准交互的玩家分工。实际需要顺序和犯错复位的谜题可先放进秘境，将复位范围限于本趟未完成的机关。多人同时触发适合之后的明确联机关卡。[世界地图](WORLDS.md#持久与临时世界) · [机关配置和持久范围](../../server/game/exploration/world_objects.go#L20) |
| 按首发内容决定 · 限时成就用什么条件 | 永久成就可以用等级、已拥有角色数或行为累计。限时成就只接受发生在窗口内的事件。已达成的限时成就活动结束后仍可领取。 | 首发限时成就按活动期内的行为计数。等级可以作为活动资格门槛。活动开放时已达标的玩家立即开始计数，其余玩家达到等级后开始计数。每条成就仍只有一个达成条件。[成就规则](OBJECTIVES.md#成就) · [目录约束](../../server/game/objectives/catalog.go#L88) |
| 按首发运营需求决定 · 邮件正文 | 游戏邮件现有来源、发件时间、附件、期限和分页。过期附件失效，保留的空信可删除。现有邮件记录没有主题或正文。 | 首发支持简短的纯文字主题和正文。溢出邮件按来源使用模板，运营补偿可填写原因和适用范围。纯通知邮件与过期空信保留策略可随运营需求另行确认。[邮件规则](MAIL.md) · [邮件记录](../../server/platform/services/economy/assets/mail.go#L19) |
| 按首发物品决定 · 食物如何使用 | 食物的分类、数量与格数已定义。体力道具有独立使用入口，普通食物的消耗规则待定。 | 首发可用食物先做主世界脱战回血，目标为当前操控的存活角色。满血、倒下或场景不符合条件时拒绝消耗。服务端在一次成功操作中确认扣除食物和回血，重试沿用结果。其他食物效果随战斗数值定义。[背包规则](INVENTORY.md) · [战斗规则](COMBAT.md) |

## 已有口径和发行缺口

- **首发转访已经确定。** 主世界到主世界允许从一个访客世界直接转到另一个，最后回自己的首次出发位置。之前的正文把转访放在家园以后，已按确认记录和双宿主用例厘清。[来访正文](WORLD_VISITS.md#离场与续接) · [原确认记录](REVIEW.md#主世界之间的来访) · [验收记录](../server/REVIEW_ACCEPTANCE.md#世界来访)
- **时间默认值可直接对齐。** 新号按建号时的自然上限取得体力。秘境每日额度用 UTC 零点重置，每周用 UTC 周一零点，活动额度按本轮开期。实现按成功领取的时点计入对应额度，入场也核对当时可用额度。若希望在重置前取得的资格占旧一期，再改这一条并补跨零点验收。[体力初始化](../../server/game/stamina/stamina.go#L218) · [重置配置](../server/CONFIGURATION.md#活动与特殊玩法入口) · [秘境领取](../../server/game/dungeons/rewards.go#L124)
- **三维首发的地图组合还需冻结。** 仓库 `config.launch.json` 的入场验收实际通过的是平面 `expedition`、`forest-chamber` 与 `forest-trial`。三维房间、飞行和多层已有单项及联机证据。正式三维主图、附图及首发秘境需要一份同版配置和客户端产物，才能验收第一站、流送、跨图和权限。目标公网机器的八人同世界与多房混合验收也属于发行阶段。[首发模板](../../server/configs/config.launch.json) · [地图定义](../../server/game/exploration/layouts.json) · [首发入口用例](../../server/game/native/launch_config_windows_test.go) · [发行验收](../server/FIRST_RELEASE.md#发行验收)

## 模块验收状态

「可收口」指已确认的首发服务端流程有实际验收证据，本轮未发现需要修改的服务端问题。正式客户端和部署仍参加发行验收。复跑用独立 PostgreSQL 和生产 GNS 宿主，选定的 23 个顶层用例实际通过，包含首发模板入场。跨宿主和战斗相关条目同时引用同一生产代码提交的上一轮证据。[上轮记录](../server/GAMEPLAY_MODULES.md#本轮验收记录)

| 模块 | 状态 | 已有证据与剩余边界 |
| --- | --- | --- |
| 账号与会话 | 已验证主链路 · 待试玩玩家手动找回 | 运营用户名开通、唯一存档、删号清理、邮箱重置码和原席接管已验证。普通试玩玩家的运营重置入口待实现及验收。真实邮件投递随选用的 SMTP 环境验收。[运营开通](../../server/platform/backend/operator_account_provision_postgres_test.go) · [删号](../../server/platform/backend/operator_account_deletion_postgres_test.go) · [换设备](../../server/game/native/authority_failover_windows_test.go) |
| 场景、续玩与来访 | 已验证主链路 · 待发行联测 | 续玩、厅内拒绝、申请与直入、换设备、访客回程和跨图复活均有真实入口证据。仍需最终地图与客户端上的连续转访、八人分散和宿主强停联合验收。对照旧夹具的房主须已入场条件。[来访与强停回归](../../server/game/native/world_visit_moves_windows_test.go) · [跨图复活](../../server/game/native/world_revival_windows_test.go) |
| 玩家资料卡 | 可收口 | 默认头像与背景、生日和展示位、公开读取、改名受控与重试已有回归。角色正式属性字段随角色内容验收。[资料卡回归](../../server/game/player_profiles_postgres_test.go) |
| 好友 | 可收口 | 5 级解锁、待申请拒绝、真实进房在线、秘境内解除限制、解除后好友直入资格撤销已有回归。[社交规则回归](../../server/game/player_social_postgres_test.go) · [好友来访权限撤销](../../server/platform/backend/personal_world_visits_postgres_test.go) |
| 玩家与世界等级 | 可收口 | 等级门槛、世界档位和冷却、对局首击锁定及经验溢出随奖励同事务已有回归。数值和平衡按实际怪物及掉落表验收。[等级和整份奖励](../../server/game/player_world_level_postgres_test.go) · [权威参战档位](../../server/game/native/world_combat_windows_test.go) |
| 角色养成 | 已有回归 · 继续定义 | 等级与突破、重复获取、技能升级、好感的已定部分有证据，角色内容继续设计。[养成回归](../../server/game/growth_postgres_test.go) · [好感回归](../../server/game/character_affinity_postgres_test.go) |
| 角色装备 | 已有回归 · 继续定义 | 基本穿戴、装备共享、销毁及属性结算已有回归，实际装备和效果表继续设计。[装备回归](../../server/game/growth_equipment_postgres_test.go) |
| 常用配队 | 可收口 | 八套、启用、存活换人、同一角色装备共享、旧快照写入保护均有回归。秘境并行准备属于秘境准入。[配队回归](../../server/game/formation_lineups_postgres_test.go) · [实战和过图](../../server/game/native/spatial_campaign_windows_test.go) |
| 实时战斗与角色生命 | 已有回归 · 继续定义 | 权威战斗和复活的现行入口有回归。正式技能、手感、目标公网时延和战斗配套内容继续设计及联调。[战斗规则](COMBAT.md) · [复活 GNS 验收](../../server/game/native/world_revival_windows_test.go) |
| 世界、地图与探索 | 拾取单位已确认 · 待 Boss 新规则和三维联测 | 地图和机关持久化、采集竞争、宝箱、地面拾取及 Boss 资格有回归。新定的 Boss 状态、领奖时限与距离待实现。首发谜题范围仍待确认，实际地图和跨区块热点待验收。[地图机关回归](../../server/game/world_object_store_postgres_test.go) · [采集](../../server/game/exploration_collections_postgres_test.go) · [掉落](../../server/game/exploration_loot_instance_postgres_test.go) · [Boss](../../server/game/world_boss_rewards_postgres_test.go) |
| 任务 | 已验证主链路及道具原子扣减 · 待活动互斥和主动重开边界 | 接取与参与、主线限制及续播、任务秘境、并发战果、进度补投和奖励有回归。活动名额的跨玩法准入待实现，主动重开沿用唯一道具交付记录仍是建议。另需验收实际首条剧情。[任务规则回归](../../server/game/quest_rules_postgres_test.go) · [投影补投](../../server/game/quest_guard_stages_postgres_test.go) · [任务场景 GNS](../../server/game/native/spatial_dungeon_windows_test.go) |
| 秘境 | 已验证主链路 · 待新准入规则和组合验收 | 单人和多人、准备、接受邀请、加载、失败、通关、领奖名单及回程有回归。待按接收者限制待答邀请，并和任务共用活动名额。还需验收准备阶段的房主离开、跨额度周期和首发内容整场。[邀请回归](../../server/game/dungeon_invite_postgres_test.go) · [通关与兑换](../../server/game/dungeon_rewards_postgres_test.go) · [入场与回程](../../server/game/native/dungeon_lifecycle_windows_test.go) |
| 成就与通行证目标 | 成就主链路通过 · 边界待定 | 授权事件去重、永久目标、三种达成状态、领取和回滚有回归。限时状态型成就的规则及通行证赛季和奖励继续列为待定。[被动统计](../../server/game/player_objectives_postgres_test.go) · [成就领取](../../server/game/player_achievements_postgres_test.go) |
| 背包 | 可收口 | 账号共享、分类和容量、唯一物品、货币、整份入包/溢出及交付回滚已验证。食物使用规则仍待确认。[背包与邮件回归](../../server/game/inventory_postgres_test.go) |
| 游戏内邮件 | 已定附件可收口 · 待运营范围 | 期限、分封、整封领取、空间不足、并发与删除已有证据。主题、正文和纯通知邮件仍待确认。[背包与邮件回归](../../server/game/inventory_postgres_test.go) |
| 领奖体力 | 可收口 | 时间补算、阶段变更、自然上限、道具重试及同 Boss/秘境奖励的扣费回滚已有回归。[恢复算法](../../server/game/stamina/stamina_test.go) · [道具接口](../../server/game/player_stamina_test.go) · [秘境领奖](../../server/game/dungeon_rewards_postgres_test.go) |
| 商城 | 已有回归 · 继续定义 | 余额、发奖、邮件及幂等的兑换机制有证据，选品、币种来源、价格和开放安排继续设计。[商城回归](../../server/game/shop_quest_items_postgres_test.go) |
| 家园 | 后续开放 | 好友访问、家具编辑与撤权、回收转赠和冷却有回归。直接续进家园、上线内容以及联机表现随家园开放验证。[家园规则](HOME.md) · [家园 GNS](../../server/game/native/world_lifecycle_windows_test.go) |

## 已确认的规则合并

1. **最先成功进入的玩法保留活动名额。** 主线、限制活动的任务和普通秘境共用这个规则。被另一项占用时，玩家可以按其玩法规则退出或放弃后再进入。任务要求的专属秘境沿用任务的名额。已有保护覆盖两项限制型任务或处于主线的部分入口，共用名额待补。[阶段与权限](COMMON_RULES.md#一次只参加一项限制活动的玩法) · [当前任务入口](../../server/game/quest_http.go#L374)
2. **分别在关键事件和领奖点开放时确定资格与期限。** Boss 以击杀确定名单，秘境以通关确定名单。两者从奖励点首次开放起计三分钟，发放按对应的领取和兑换规则结算。Boss 当前仍从击杀时计时。[资格和结算](COMMON_RULES.md#领奖资格与结算) · [Boss 时钟](../../server/game/exploration/boss_store.go#L44) · [秘境时钟](../../server/game/dungeons/results.go#L132)
3. **用同一份回程和状态保留规则。** 先查原场能否续接，再决定目标世界和落点，最后应用已有的状态保留或复活规则。来访结束和秘境退场各自使用已保存的出发处或入场前安全点。服务端现有场景模块共用交接和回执。[回程与复活](COMMON_RULES.md#回程与复活) · [场景模块](../server/GAMEPLAY_MODULES.md#跨模块用例)
4. **Boss 按实际参战者保留战斗。** 同一次遭遇仍有在线、存活玩家参战时保留血量和强度。房主和访客重进使用同一判定。已生成的个人奖励点各自保留资格和期限。服务端现有房主重进与传送路径须对齐。[Boss 规则](EXPLORATION_REWARDS.md#大世界-boss-领奖) · [当前实现](../server/PLAYER_WORLDS.md#关键遭遇和个人掉落)
5. **Boss 和秘境的领奖点共用三维交互范围规则。** 确认兑换时检查一次当前位置。普通地面素材沿用现有交互和资格规则。Boss 还需接入服务端范围检查。[交互规则](COMMON_RULES.md#成功结算) · [Boss 兑换入口](../../server/game/world_boss_rewards.go#L31) · [秘境奖励入口](../../server/game/dungeon_rewards.go#L28)

待补的服务端实现和验收见[最新差异](../server/REQUIREMENTS_GAPS.md#规则确认后的实现差异)。
