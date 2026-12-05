# 玩法需求与服务端实现差异

本次审查基线为 `2c23947`。以下清单列出从已确认的玩法规则核对到服务端入口、房间权限、持久化和结算时发现的差异。每条附有当前行为、证据和修复后的验收条件。已复现的条目注明了测试边界。源码确认的条目仍需在修复时补实际用例。首发和后续开放条件沿用各模块的需求。[玩法需求索引](../requirements/README.md) · [共用玩法规则](../requirements/COMMON_RULES.md) · [原清单验收记录](REVIEW_ACCEPTANCE.md)

## 已确认差异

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

任务的参与规则可以配置为接取即进入，活动区由任务配置决定。**已在 PostgreSQL 上调用接取处理器复现。** 共享主世界中的支线配置 `on_accept` 和活动区，目录校验通过。接取时，处理器遇到没有专用地图的受限任务就拒绝进入，因此玩家也无法接取。[任务进入和活动区](../requirements/QUESTS.md#任务与参与) · [进入条件校验](../../server/game/quest_entry.go#L45) · [接取处理器](../../server/game/quest_http.go#L145)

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

角色第 2 至第 7 次获得，应每次给一份命座材料。第 8 次起，应每次返还一份抽取道具并给积分。**源码确认。** 角色模板的关联校验检查奖励键是否冲突，未限制这些周期性奖励的背包类型。若奖励定义为唯一重要物品，第二份会按背包规则静默跳过，获取次数仍推进。[重复获得](../requirements/CHARACTERS.md#重复获得) · [唯一物品规则](../requirements/INVENTORY.md#重要物品) · [模板校验](../../server/game/template.go#L124) · [重复次数与发奖](../../server/game/growth_acquisition.go#L37) · [唯一物品去重](../../server/platform/services/economy/assets/delivery.go#L132)

验收时用一份唯一物品的错误配置检查启动拒绝及诊断。再用可累积的材料和抽取道具，从第 2 次至第 9 次连续验证实际到账、邮件溢出、积分及重试。

### 11 商城可扣费后寄出空背包也领不了的邮件

一种材料或食物只能占一格，每格最多 999。容量不足可整份寄送，邮件附件整封领取。**已用真实 HTTP 和 PostgreSQL 复现。** 商城配置送出 1,000 份同种材料，购买后余额已扣，邮件已生成。背包为空也不能领，未领取附件的邮件不能主动删除。共享的奖励和邮件层会接收这种数量，因此配置过大的运营附件或其他直发奖励也需检查。[背包容量](../requirements/INVENTORY.md#分类与格数) · [邮件领取](../requirements/MAIL.md#领取与删除) · [商城兑换](../requirements/SHOP.md) · [奖励校验与容量规划](../../server/platform/services/economy/assets/delivery.go#L113) · [附件领取](../../server/platform/services/economy/assets/mail.go#L145)

验收时对各发奖入口检查理论可领取量，确保这类商城兑换不会扣费成功后交付不可领取的附件。复测 999、1,000、暂时没有空格、同类附件合并、运营发送和币种余额溢出，保留整份判断和原领取限制。

### 12 养成经验可以算出本来能避免的超限找零

升级结算要按允许的经验材料面额找零，余数向下舍去。**Go 计算用例已复现。** 面额为 25 和 101，找回 100,829 经验时，当前函数给 4,017 个小面额和 4 个大面额。用 78 个小面额与 979 个大面额可给出同等经验，且每种都在 999 内。当前找零只对能整除最小面额的较大面额做进一步兑换。多出的同种材料进入上述不可领取的附件路径，完整养成结算仍需复验。[升级经验与找零](../requirements/CHARACTERS.md#升级经验结算) · [背包容量](../requirements/INVENTORY.md#分类与格数) · [共享找零函数](../../server/game/growth_levels.go#L162)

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

## 仍待复验的边界

| 场景 | 已有依据 | 验收条件 |
| --- | --- | --- |
| 转往另一个来访世界时，目标在释放来源席位后关闭 | 过图先校验目标，再退出来源、记下已离场，最后取目标票。取票返回确定拒绝时，当前分支会清理过图任务。此前恢复测试覆盖了成功迁移与返回首次出发点。尚未在两个宿主间卡住目标拒绝的窗口。 [来访过图](../../server/game/world_visit_moves.go#L221) · [来访与回程规则](../requirements/WORLD_VISITS.md#离场与续接) | 注入目标房主下线或撤权。玩家仍可继续原来访，或得到明确可用的安全回程，最终只持有一个席位。连同任务期间限制、换设备后继续和重复操作一起验。 |
| 房主原席过期后仍有大厅心跳 | 已复现大厅心跳可放行新访问。已有访客的保留和回收判断还要联测，避免把准确的原席恢复期限和账号在线租约混用。 [房主在线判断](../../server/platform/services/rooms/admission/visit_presence.go) · [来访规则](../requirements/WORLD_VISITS.md#离场与续接) | A 和 B 已在一个世界。A 短断时 B 可以继续，A 的原席确认超期后即使大厅心跳仍存，B 能收到离场原因并取回原出发点。 |
| 正式开服配置与发布产物 | 已核对仓库示例和默认目录。首发内容文件、发布包和最终拓扑仍需在同一个候选构建上代入核对。 [首版发行验收](FIRST_RELEASE.md#发行验收) | 确认实际选装的地图、活动、成长和掉落表，跑真实八人同世界、首发地图、目标公网和跨节点恢复，保留货币与物品对账。 |

## 待确认的规则

| 场景 | 当前行为与需要确定的边界 |
| --- | --- |
| 一次击杀掉多种素材时，背包容量判断的单位 | 需求同时说每名玩家获得同一份随机清单，及装不下整份时留在原地。实现把清单按物品拆成各有 ID 的地面掉落，拾取按单个掉落入包。需要明确「整份」究竟是本次击杀的个人素材清单，还是单个地面掉落。可用两种素材仅其中一种有空间的案例做回归。 [掉落规则](../requirements/EXPLORATION_REWARDS.md#怪物掉落) · [地面掉落生成](../../server/game/exploration/guard_rewards.go#L181) · [拾取事务](../../server/game/exploration_loot.go#L277) |
| 限时成就是否可用玩家等级或角色拥有数作为条件 | 需求列出等级例子和按发生时间统计的限时成就。目录当前只允许常驻成就使用等级和角色拥有数，带期限的条件只接受事件。若要开放某段时间内首次达到等级或角色数，需要定义在活动前已达到的玩家如何计入。 [成就条件](../requirements/OBJECTIVES.md#成就) · [条件校验](../../server/game/player_objectives.go#L85) |
| 后续开放家园后，房主从家园退出再登入时的第一站 | 已用 PostgreSQL 和 GNS 核对。家园移动后退出，重新登入点「开始游戏」取得主世界的票，随后明确进入家园才恢复上次保存的家园坐标。需在家园开放前明确是直接续进家园，还是先进入主地图、再恢复家园落点。家园访问、存储与回程仍按其各自规则验收。 [世界与地图](../requirements/WORLDS.md#持久与临时世界) · [家园规则](../requirements/HOME.md) · [家园落点](../../server/game/home_world.go) · [开始游戏](../../server/game/player_save.go) |

## 核对范围与回归证据

这里记录已核对的模块及入口。既有回归证明的是表内的具体行为。上面的差异、配置组合和待复验场景仍需各自闭环。[原清单验收](REVIEW_ACCEPTANCE.md)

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
