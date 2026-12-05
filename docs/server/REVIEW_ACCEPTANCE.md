# 玩法差异验收

本清单记录第一轮文档与设计预期差异的两组验收结果。按现行玩法需求检查服务端实现所发现的差异统一见实现差异清单。[原始需求核对记录](../requirements/REVIEW.md) · [共用玩法规则](../requirements/COMMON_RULES.md) · [服务端实现差异清单](REQUIREMENTS_GAPS.md)

服务端条目通过生产入口验收后记录证据。标为客户端的条目列出接入归属。涉及通信协议或模拟的条目验证当前 v1 的宿主及相应的协议接收方。

## 影响第一版

### 账号与游戏会话

| 子单元 | 验收状态与证据 |
| --- | --- |
| [首轮试玩的账号开通](../requirements/REVIEW.md#首轮试玩的账号开通) | 已修正并验证。默认不挂公开注册及自助注销，具有开通权限的运营可以创建账号，玩家登录后取得主角和已进入教程的存档。[首轮场景回归](../../server/game/player_save_postgres_test.go) |
| [注销后的账号数据](../requirements/REVIEW.md#注销后的账号数据) | 已修正并验证。PostgreSQL 双宿主测试覆盖运营权限、原键重试、审计与好友清除和随机回执。支付收据继续可查，其他参与者的延迟结算仍可重放。[运营注销](../../server/platform/backend/operator_account_deletion_postgres_test.go) · [跨域数据清理](../../server/platform/backend/account_delete_store_postgres_test.go) · [订单回归](../../server/platform/backend/operator_purchases_postgres_test.go) |

### 玩家存档与续玩

| 子单元 | 验收状态与证据 |
| --- | --- |
| [开始游戏的入口名称](../requirements/REVIEW.md#开始游戏的入口名称) | 客户端。游戏开始按钮文案。 |
| [大世界 Boss 战退出后的落点](../requirements/REVIEW.md#大世界-boss-战退出后的落点) | 已修正。真实 PostgreSQL `TestPostgresWorldSafetyFollowsEachVisitorAndBossExit` 验证 Boss 战的权威退场快照选择上次安全的副地图坐标。随 Boss 刷新联测复核完整退场。 |
| [安全点的记录条件](../requirements/REVIEW.md#安全点的记录条件) | 已修正。`TestPostgresWorldSafetyFollowsEachVisitorAndBossExit` 核对受威胁的位置不会覆盖记录；双宿主 `TestPostgresDungeonPartyAdmissionAndReturn` 核对过图入场时房主及访客各自写入入口。 |
| [重新入场的安全落点](../requirements/REVIEW.md#重新入场的安全落点) | 「开始游戏」的存档重进依次校验安全点、可用信标和世界起点。PostgreSQL `TestPostgresPlayerSafeReturnPersistsDefeatedFormation` 核对落点选择，`TestPostgresPersistentWorldScopesRoundTrip` 核对安全点与地图键归档。宿主故障后重进也已验证双方各用所在世界的安全点，见 [实现差异清单第 02 条验收](REQUIREMENTS_GAPS.md#修复与验收记录)。 |
| [从他人世界返回自己主世界的位置](../requirements/REVIEW.md#从他人世界返回自己主世界的位置) | 已转换为持久出发地图与坐标。双宿主 `TestPostgresWorldVisitApprovalMovesAcrossHostsAndPreservesOrigin` 验证连续两次来访后主动返回同一出发点。整队阵亡的回程在复活条目验收。 |
| [主线进入秘境前的存档进度](../requirements/REVIEW.md#主线进入秘境前的存档进度) | 原已有入场前节点和权威结算边界。真实 PostgreSQL＋GNS `TestPostgresSpatialDungeonEntryAndClear/quest_clear_reward` 从主线交互进入，超时后从同一节点开启新场，凭据和奖励在权威通关时才结算。 |
| [主线和支线的任务场景续玩](../requirements/REVIEW.md#主线和支线的任务场景续玩) | 已修正支线退出游戏时被结束参与的路径。真实 PostgreSQL＋GNS `TestPostgresSpatialDungeonEntryAndClear/side_dialogue_resume_and_exit` 验证原席短时重连和原席释放后正常续玩都保留同一个任务场景；主线节点另由 `quest_clear_reward`、`TestPostgresQuestMainExplicitRestart` 验证。 |
| [带动画演出的剧情对话续接](../requirements/REVIEW.md#带动画演出的剧情对话续接) | 服务端已修正。`side_dialogue_resume_and_exit` 核对 `POST /v1/player-save/continue` 返回原支线地图、场景与对话节点。`TestPostgresQuestMainExplicitRestart` 核对主线对话续接及主动重置。动画播放归客户端。 |

### 玩家资料卡

| 子单元 | 验收状态与证据 |
| --- | --- |
| [改名道具的首版范围](../requirements/REVIEW.md#改名道具的首版范围) | 已修正并验证。默认发放被拒，已有背包物品仍可在实际改名接口消耗。重试只扣一件。[资料卡回归](../../server/game/player_profiles_postgres_test.go) |

### 好友

| 子单元 | 验收状态与证据 |
| --- | --- |
| [好友功能的解锁等级](../requirements/REVIEW.md#好友功能的解锁等级) | 已修正并验证。玩家 4 级仍禁止访问，5 级可申请好友及关注游戏状态。[好友入口回归](../../server/game/player_social_postgres_test.go) |
| [待处理的好友申请](../requirements/REVIEW.md#待处理的好友申请) | 已修正并验证。原申请与通知保留，双宿主上的重复提交返回 409，批量中存在冲突时整批回滚。[好友批量回归](../../server/platform/backend/social_batches_postgres_test.go) |
| [秘境内解除好友的限制](../requirements/REVIEW.md#秘境内解除好友的限制) | 已修正并验证。单人及批量请求在关系事务内拒绝。使用正式宿主、PostgreSQL 和 GNS 在秘境内尝试解除，原好友关系保留。[好友入口回归](../../server/game/player_social_postgres_test.go) · [正式秘境联测](../../server/game/native/dungeon_party_windows_test.go) |
| [登录后尚未入场的在线状态](../requirements/REVIEW.md#登录后尚未入场的在线状态) | 已修正并验证。跨宿主登录及发大厅心跳保持离线，实际 GNS 入场后显示在线，投影过期后大厅心跳不能续为在线。[好友状态回归](../../server/game/player_social_postgres_test.go) · [正式秘境联测](../../server/game/native/dungeon_party_windows_test.go) |

### 玩家等级与世界等级

| 子单元 | 验收状态与证据 |
| --- | --- |
| [突破与手动调档的来访前提](../requirements/REVIEW.md#突破与手动调档的来访前提) | 手动调档原已符合，已修正突破入场。真实房间内有访客时拒绝入场，离席后完成任务即应用新档位。手动调档沿用相同的占用判定。[世界等级回归](../../server/game/player_world_level_postgres_test.go) · [正式世界联测](../../server/game/native/world_combat_windows_test.go) |
| [三维探索的定档时机](../requirements/REVIEW.md#三维探索的定档时机) | 已修正。原生 `TestSpatialGuardRanksOnEffectiveHitAndResetsAfterLosingFocus` 核对锁定目标时尚未定档，怪物首次命中按当时两席和世界档位锁定。重置后的首次玩家命中重新定档，远射测试覆盖仇恨范围外。 |

### 角色成长

| 子单元 | 验收状态与证据 |
| --- | --- |
| [秘境的角色养成限制](../requirements/REVIEW.md#秘境的角色养成限制) | 已修正。账号事务内查询本世界和公开匹配的准备阶段及当前秘境席位。双宿主 PostgreSQL＋GNS `TestPostgresDungeonPartyAdmissionAndReturn`、`TestPostgresDungeonMatchCanWithdrawReady` 验证准备和入场后的拒绝。 |

### 角色装备

| 子单元 | 验收状态与证据 |
| --- | --- |
| [角色的攻击附加属性与光锥的命途关联](../requirements/REVIEW.md#角色的攻击附加属性与光锥的命途关联) | 已修正。`TestPostgresLightConeUsesPathAndIgnoresAttackElement` 验证同元素异命途拒绝、异元素同命途可穿戴。原生近战与投射物回复携带权威施放角色的攻击属性。 |
| [秘境的换装和装备养成限制](../requirements/REVIEW.md#秘境的换装和装备养成限制) | 已修正。双宿主 `TestPostgresDungeonPartyAdmissionAndReturn` 验证取消准备后可移除原配装并再次准备，入场看到新属性；`TestPostgresDungeonMatchCanWithdrawReady` 验证公开匹配全员准备前锁定配装，按确认时的装备及入场时的血量进入。 |

### 常用配队与出战

| 子单元 | 验收状态与证据 |
| --- | --- |
| [已保存配队的删除与清空](../requirements/REVIEW.md#已保存配队的删除与清空) | 已修正。真实 PostgreSQL `TestPostgresSavedFormationLimit` 核对删除入口拒绝、未出战队保留 ID 与空成员列表、出战队不能清空、空队不能出战和并发配队上限。当前 v1 的 SDK 和客户端类型已同步。 |

### 实时战斗

| 子单元 | 验收状态与证据 |
| --- | --- |
| [攻击者本机的受击反馈和伤害数字](../requirements/REVIEW.md#攻击者本机的受击反馈和伤害数字) | 服务端已修正。`TestSpatialMeleeSamplesOnlyOverlappingUnobstructedTargets` 核对一次攻击保留输入序号并返回每个实际中招目标的扣血量。SDK 读取真实命中，反馈预测和显示归客户端。 |
| [仇恨锁定与玩家战斗状态](../requirements/REVIEW.md#仇恨锁定与玩家战斗状态) | 已修正。原生 `TestSpatialOutsideAggroHitKeepsGrowthAvailableAndGrantsNoAffinity` 核对仇恨范围外击杀仍记击杀、无好感、能发起养成。真实 GNS `TestPostgresSpatialCampaignTravelFormationAndBeacon` 核对进入守卫范围后养成和调整队伍被拒。 |
| [怪物脱战后的恢复与重新定档](../requirements/REVIEW.md#怪物脱战后的恢复与重新定档) | 已修正。`TestSpatialGuardRanksOnEffectiveHitAndResetsAfterLosingFocus` 验证最后目标离开后立即恢复初始生命，世界调档只影响下一次有效命中创建的遭遇。 |
| [近战静态攻击体积的遮挡判定](../requirements/REVIEW.md#近战静态攻击体积的遮挡判定) | 已修正。原生 `TestSpatialMeleeSamplesOnlyOverlappingUnobstructedTargets` 覆盖整墙遮挡、不经遮挡的交叠边缘，以及同一次出招对两个命中目标分别结算。 |
| [跨地图传送时保留已射出的箭](../requirements/REVIEW.md#跨地图传送时保留已射出的箭) | 已修正。源房按发射时的归属与数值继续推进，最后一席离开后仍完成有限飞行。随离席取消未释放蓄力。真实 GNS 传送后由原图访客收到原施放者的命中 `TestPostgresSpatialCampaignTravelFormationAndBeacon`。平面地图回放及席位复用 `TestExpeditionDetachedArrowHitsAfterRestoreAndSeatReuse`。 |
| [蓄力普攻和蓄力技能](../requirements/REVIEW.md#蓄力普攻和蓄力技能) | 已实现。三维普攻和技能、平面投射物使用松手结算与同动作冷却，协议和 C# SDK 同步。跨图取消、实战时序与恢复见 `TestPostgresSpatialCampaignTravelFormationAndBeacon`、`TestSpatialHoldTiersUseReleasePoseAndSharedCooldown`、`TestExpeditionLongbowThroughColdCorridorOverUDP`。 |

### 阵亡与复活

| 子单元 | 验收状态与证据 |
| --- | --- |
| [大世界意外死亡后的复活](../requirements/REVIEW.md#大世界意外死亡后的复活) | 已修正。真实 PostgreSQL 与 GNS 的 `TestPostgresSpatialAccidentAndTimedRevival` 从权威三维危害区触发坠落，核对本人最近保存的安全位置及 20% 血量，并与随后被守卫击倒的满血规则联测。 |
| [整队阵亡后重新进入游戏](../requirements/REVIEW.md#整队阵亡后重新进入游戏) | 已修正。续接有效来访按访客自己的信标落点恢复，来访失效时在自己世界的原出发点复活。重进时把满血写回出战编队所有成员，包括仍在替补的角色。真实 PostgreSQL 与两宿主 GNS 核验 `TestPostgresVisitorRevivesAtPersonalBeaconAcrossMaps`，任务和原席自动处理见 `TestPostgresTutorialReentryRevivesAtHiddenStart`、`TestPostgresSpatialAccidentAndTimedRevival`。 |
| [主世界整队复活后的血量](../requirements/REVIEW.md#主世界整队复活后的血量) | 已修正。真实 GNS 的 `TestPostgresVisitorRevivesAtPersonalBeaconAcrossMaps` 验证跨图确认满血并重取同一张票，`TestPostgresSpatialAccidentAndTimedRevival` 验证同图到期和原席重连满血。 |
| [重生信标内的即时回血](../requirements/REVIEW.md#重生信标内的即时回血) | 已修正。`TestPostgresBeaconRecoversWholeFormation` 核对进范围后满血、切出复活的后台角色和血量落库。原生 `TestSpatialBeaconsRespectHeightAndWithdrawingBody` 核对错层隔离、退场体自身位置和回后台后的回血。 |
| [重生信标的解锁与生效](../requirements/REVIEW.md#重生信标的解锁与生效) | 已修正。双宿主 GNS 的 `TestPostgresVisitorRevivesAtPersonalBeaconAcrossMaps` 验证走进锁定点不会解锁、房主交互发布已解锁、访客可使用但无权解锁。原生 `TestExpeditionBeaconRestoresOnlyOccupyingFormation` 核对解锁前没有治疗及检查点恢复。 |
| [地图怪物禁区](../requirements/REVIEW.md#地图怪物禁区) | 已修正。`TestSpatialGuardCannotPursueAcrossSeparateMonsterExclusionZone` 验证移动中的三维守卫停在独立禁区外，玩家进入禁区后怪物解除目标并无法命中。`TestExpeditionRevivalPointProtectsAgainstGuards` 覆盖平面禁区。 |
| [主世界的起始重生信标](../requirements/REVIEW.md#主世界的起始重生信标) | 已修正。`TestPostgresSpatialAccidentAndTimedRevival` 验证没有后续信标时回到三维起点，`TestPostgresTutorialReentryRevivesAtHiddenStart` 验证起始信标未加入公开地图。 |
| [玩家在来访世界的信标和安全点记录](../requirements/REVIEW.md#玩家在来访世界的信标和安全点记录) | 已修正。PostgreSQL `TestPostgresWorldBeaconsUseAuthoritativeVisitOrder` 验证访客本人信标比房主解锁优先、缺记录用房主最后解锁，旧事件不会覆盖新的到访。双宿主跨图复活验证访客记录独立于自己的世界。 |
| [任务场景的重生信标](../requirements/REVIEW.md#任务场景的重生信标) | 已修正。`TestMainQuestDungeonCannotContainAnimatedDialogue` 核对缺少系统信标时拒绝任务配置。`TestPostgresTutorialReentryRevivesAtHiddenStart` 用真实登录和 GNS 核对教程从阵亡存档到教程信标，而不是本世界普通营地。 |
| [整队阵亡后的复活提示](../requirements/REVIEW.md#整队阵亡后的复活提示) | 服务端已修正。GNS `TestPostgresSpatialAccidentAndTimedRevival` 核对快照倒计时、到期触发和原席重连提前执行；`TestPostgresVisitorRevivesAtPersonalBeaconAcrossMaps` 核对主动确认。客户端负责呈现。 |

### 世界来访

| 子单元 | 验收状态与证据 |
| --- | --- |
| [主世界来访的解锁与默认权限](../requirements/REVIEW.md#主世界来访的解锁与默认权限) | 已修正。`TestPostgresWorldVisitUnlockAndApprovalWindow` 从真实账号经验变更验证 4 级拒绝、5 级默认好友申请和默认档拒绝陌生访客。 |
| [主世界之间的来访](../requirements/REVIEW.md#主世界之间的来访) | 已修正。权威原席和任务限制共同决定出发资格。双宿主 `TestPostgresWorldVisitApprovalMovesAcrossHostsAndPreservesOrigin` 验证大厅拒绝、两次主世界连续来访和单一席位。 |
| [来访申请的审批时限与数量](../requirements/REVIEW.md#来访申请的审批时限与数量) | 已修正。真实 PostgreSQL `TestPostgresWorldVisitUnlockAndApprovalWindow` 验证双请求竞争、重复请求使用原截止时间、迟到审批拒绝与超时后释放申请名额。提示归客户端。 |
| [来访的传送与入场落点](../requirements/REVIEW.md#来访的传送与入场落点) | 服务端已修正。双宿主 `TestPostgresWorldVisitApprovalMovesAcrossHostsAndPreservesOrigin` 验证批准后由服务端签发落到房主副地图安全点的座位，再通过实时入场。客户端接收通知和展示过图。 |
| [来访档位变更时的在场访客](../requirements/REVIEW.md#来访档位变更时的在场访客) | 已修正。双宿主 `TestPostgresDungeonPartyAdmissionAndReturn` 核对关闭来访挡住新申请人，已入场访客仍可重连原席。 |
| [房主短时断网时的访客](../requirements/REVIEW.md#房主短时断网时的访客) | 已修正。双宿主 `TestPostgresWorldVisitApprovalMovesAcrossHostsAndPreservesOrigin` 核对 HTTP 在线状态已过期时仍可在房主重连期限内留场，房主逾期后收回客席并从原出发点恢复。`TestPostgresProductionWorldLifecycles/owner_presence_expires` 核对拒绝新来访时保留玩家原席。 |

### 世界探索与奖励

| 子单元 | 验收状态与证据 |
| --- | --- |
| [大世界宝箱的击杀解锁条件](../requirements/REVIEW.md#大世界宝箱的击杀解锁条件) | 已修正。真实 PostgreSQL 和双宿主 GNS `TestPostgresWorldCombatLocksRankAndPartyPerEncounter` 验证访客击杀附属地图守卫后房主能查看并领取宝箱。原领取路径的房主权限、并发和重复请求仍由 `TestPostgresWorldCollectionClaimsHaveOneOwnerAndGeneration` 覆盖。 |
| [怪物是否刷新与出现条件](../requirements/REVIEW.md#怪物是否刷新与出现条件) | 已修正。真实 GNS `TestPostgresWorldCombatLocksRankAndPartyPerEncounter` 实测附属地图开箱后按初始延迟出现第二组怪。PostgreSQL `TestPostgresSpawnActivationUsesCommittedConditionAndReopens` 验证两个前置条件、绝对期限与永久击败。原生 `TestExpeditionSpawnGateAndPermanentDefeatSurviveCheckpoint` 验证检查点续跑与重复通知，`TestPostgresOrdinaryGuardRefreshCommitsWithDrops` 验证奖励失败时不写冷却。 |
| [主世界各地图的地面素材掉落](../requirements/REVIEW.md#主世界各地图的地面素材掉落) | 已修正。`TestCatalogRestrictsGroundLootToPermanentAdventureMaps` 核对配置范围。真实 PostgreSQL 和 GNS `TestPostgresWorldCombatLocksRankAndPartyPerEncounter` 实际击杀主地图和附属地图各一只普通怪，核对各自的掉落归属和数量。 |
| [主世界普通怪掉落与 Boss 领奖资格](../requirements/REVIEW.md#主世界普通怪掉落与-boss-领奖资格) | 已修正。真实 PostgreSQL 和双宿主 GNS `TestPostgresWorldCombatLocksRankAndPartyPerEncounter` 验证不同地图中的短线保留席仍分到地面素材，另一地图的玩家拥有 Boss 资格，返回原地图可领取两类奖励，后来访客领不到旧奖励。 |
| [地图重开后的地面掉落与 Boss 领奖](../requirements/REVIEW.md#地图重开后的地面掉落与-boss-领奖) | 已修正。真实 PostgreSQL `TestPostgresGroundDropsReopenWithWorldAndMap` 与 `TestPostgresWorldBossLocksRosterAndRedeemsAtomically` 用不同房间和 epoch 在原地图领取，验证坐标和原期限保留、过期清除与已领回执重试。 |
| [地面拾取与 Boss 领奖的服务端校验](../requirements/REVIEW.md#地面拾取与-boss-领奖的服务端校验) | 已修正。真实 GNS `TestPostgresWorldCombatLocksRankAndPartyPerEncounter` 在远离原点的情况下通过 HTTP 领取自己的两类奖励，拒绝他人掉落、错误地图和迟到者。PostgreSQL 回归核对背包不足不入账也不寄信、Boss 体力和奖励只结算一次。交互范围归客户端。 |
| [房主与访客重进时的大世界 Boss 状态](../requirements/REVIEW.md#房主与访客重进时的大世界-boss-状态) | 已修正。真实 PostgreSQL 与 GNS `TestPostgresWorldBossReentryUsesOwnerAndNearbyAllies` 核对访客重进保留受伤 Boss、房主传送返回时按附近存活队友判定是否刷新、房主重新登录后刷新断线时的主地图或附属地图 Boss。原奖励兑换点与资格保留。 |

### 任务

| 子单元 | 验收状态与证据 |
| --- | --- |
| [离开任务地图时的回程落点](../requirements/REVIEW.md#离开任务地图时的回程落点) | 已修正。真实 PostgreSQL＋GNS `tutorial_landing` 验证教程原场移动和再入场，`quest_clear_reward` 验证主线通关后的配置落点，`side_dialogue_resume_and_exit` 验证主动退出后返回起始地图的实际出发坐标。 |
| [主线动画剧情的场景边界](../requirements/REVIEW.md#主线动画剧情的场景边界) | 原已有任务内容校验。`TestMainQuestDungeonCannotContainAnimatedDialogue` 确认设在秘境外的对话可装载，同一个节点移入秘境后配置被拒绝。 |

### 秘境

| 子单元 | 验收状态与证据 |
| --- | --- |
| [秘境内切换操控角色](../requirements/REVIEW.md#秘境内切换操控角色) | 已修正。真实 PostgreSQL 和 GNS `TestPostgresSpatialDungeonEntryAndClear/mechanism_state` 在曾禁切换的场景发送两次普通切换，并通过实际机关接口切换到试用角色。回执及权威快照确认操控对象。 |
| [本世界秘境邀请的弹窗与接受](../requirements/REVIEW.md#本世界秘境邀请的弹窗与接受) | 服务端已修正。双宿主 `TestPostgresDungeonPartyAdmissionAndReturn` 核对通知只发布一次、旁人无权接受、接受重试和接受前不能准备。邀请弹窗归客户端。 |
| [本世界秘境组队的准备地点](../requirements/REVIEW.md#本世界秘境组队的准备地点) | 已修正。真实 PostgreSQL 和双宿主 GNS `TestPostgresLinkedDungeonWaitsForEligibleLateTeammate` 验证访客在另一张主世界地图收到并接受邀请，从实际地图准备，在入口取得自己的安全点和入场票。 |
| [进入秘境待准备状态前的资格校验](../requirements/REVIEW.md#进入秘境待准备状态前的资格校验) | 已修正。真实 PostgreSQL `TestPostgresDungeonInviteChecksQualificationBeforePreparation` 核对开放、解锁、额度和到期；双宿主 `TestPostgresDungeonMatchRejectsIneligibleQueuedPlayerBeforeProposal` 核对已排队玩家资格变化时不进入准备，其他合格玩家仍在队列；`TestPostgresDungeonPartyAdmissionAndReturn` 核对确认时的编队资格。 |
| [普通秘境入场前的安全点记录与正常回程](../requirements/REVIEW.md#普通秘境入场前的安全点记录与正常回程) | 已修正。真实 PostgreSQL 和 GNS `TestPostgresSoloAndPublicDungeonReturnUseTheDepartedWorld` 验证单人出发前记录好友世界实际坐标、返回已获准来访，以及公开匹配时目的地关闭改回自己世界。`TestPostgresDungeonPartyAdmissionAndReturn` 验证本世界成员各自在实际安全点回程并重试取票。`TestPostgresDungeonReturnResumesWhenWorldReopens` 验证跨宿主补办等待中的回程。 |

### 背包

| 子单元 | 验收状态与证据 |
| --- | --- |
| [背包和货币的玩家归属](../requirements/REVIEW.md#背包和货币的玩家归属) | 原已符合。建号绑定账号唯一背包，切换角色仍读写同一资产和回执。已核验两个角色与另一个账号的隔离。[PostgreSQL 背包回归](../../server/game/inventory_postgres_test.go) |
| [直接奖励整份入账或寄送](../requirements/REVIEW.md#直接奖励整份入账或寄送) | 已修正并验证。资产模块一次预留整笔格数、堆叠及币种空间。通过任务、成就、普通秘境和大世界 Boss 的结算，核验原回执、整份溢出和扣费失败回滚。[秘境事务](../../server/game/dungeon_rewards_postgres_test.go) · [GNS 秘境领奖](../../server/game/native/dungeon_rewards_windows_test.go) |

### 游戏内邮件

| 子单元 | 验收状态与证据 |
| --- | --- |
| [邮件附件整份领取](../requirements/REVIEW.md#邮件附件整份领取) | 已修正并验证。经 `/v1/player-save/mail/{mail}/claim` 验证其他账号无权领取、缺一格整笔拒绝、腾出空间后重试，以及两个并发请求只入账一次。[PostgreSQL 背包回归](../../server/game/inventory_postgres_test.go) |
| [邮件附件按类别和星级过期](../requirements/REVIEW.md#邮件附件按类别和星级过期) | 已修正并验证。四星和五星光锥及圣物分别跟随对应期限，跨账号档案保持期限，清理只移除到期附件。[PostgreSQL 背包回归](../../server/game/inventory_postgres_test.go) |
| [邮件按附件有效期分封](../requirements/REVIEW.md#邮件按附件有效期分封) | 已修正并验证。v1 邮件保存共同期限，回执记录各封邮件。注入第二封写入失败后整笔回滚，移除故障后原键可成功重试。客户端协议模型及现有使用处同步通过 C# 构建。[PostgreSQL 背包回归](../../server/game/inventory_postgres_test.go) |

### 商城兑换

| 子单元 | 验收状态与证据 |
| --- | --- |
| [商城商品的奖励范围](../requirements/REVIEW.md#商城商品的奖励范围) | 已修正并验证。启动入口以实际背包配置拒绝含唯一重要物品的商品。经兑换入口重查原回执，验证同键并发、余额不足及保存回执失败时回滚。[启动配置校验](../../server/cmd/astra/gameplay_test.go) · [兑换事务](../../server/game/shop_quest_items_postgres_test.go) |

## 已确认但不影响第一版

### 账号与游戏会话

| 子单元 | 验收状态与证据 |
| --- | --- |
| [玩家自助注销的冷却期](../requirements/REVIEW.md#玩家自助注销的冷却期) | 已修正。通过 PostgreSQL 双宿主入口验证 30 天期限、登录暂停、原存档保留、跨宿主取消、到期执行、运营加速和清理中断重试。独立装配从空库运行账号与存储、聊天、收件箱和公会清理。[自助注销回归](../../server/platform/backend/account_deletion_worker_postgres_test.go) · [按需装配](../../server/examples/assembly) |
| [网页玩家中心的注销和恢复](../requirements/REVIEW.md#网页玩家中心的注销和恢复) | 客户端。网页玩家中心内的注销和取消申请入口。 |

### 实时战斗

| 子单元 | 验收状态与证据 |
| --- | --- |
| [抗打断状态与蓄力受击](../requirements/REVIEW.md#抗打断状态与蓄力受击) | 已实现，首版配置没有授予途径。后续开启的地图允许受信逻辑授予角色限时状态。实战覆盖首版拒绝授予、存活时继续保持、致命受击和状态到期时取消 `TestSpatialChargeInterruptionAndResistance`。 |

### 家园

| 子单元 | 验收状态与证据 |
| --- | --- |
| [家园的世界归属](../requirements/REVIEW.md#家园的世界归属) | 已修正。`TestCatalogHomeRequiresExplicitEnablement` 核对首版关闭、显式启用后独立挂载。真实 PostgreSQL `TestPostgresPersistentWorldScopesRoundTrip` 核对家园独立 ID、家具、来访档位和角色坐标归档。 |
| [家园来访的场景和回程](../requirements/REVIEW.md#家园来访的场景和回程) | 已修正。双宿主 `TestPostgresDungeonPartyReadyFromIndependentHome` 核对主世界与家园互通、非好友拒绝、获批后离线房主的家园可来访，以及主动结束来访或原席失效后返回最初的家园坐标。`TestPostgresProductionWorldLifecycles/home_visits` 核对改档后原访客可重连、解除好友后收回席位。 |
| [家园的血量与阵亡](../requirements/REVIEW.md#家园的血量与阵亡) | 已修正。`TestPostgresDungeonPartyReadyFromIndependentHome` 核对家园 GNS 快照无血量和复活状态，离开家园后按持久冒险血量入场。地图加载拒绝家园敌人和战斗配置。`TestPostgresProductionWorldLifecycles` 核对开箱、机关和家具操作。血量显示归客户端。 |
| [家园中的秘境准备](../requirements/REVIEW.md#家园中的秘境准备) | 已修正。双宿主 `TestPostgresDungeonPartyReadyFromIndependentHome` 核对已接受邀请者从家园准备、入口集合票可重试，随后进入同一场秘境。出秘境后通过来访回程恢复原家园位置。准备界面归客户端。 |

## 汇总验收

2026 年 12 月 5 日在 Windows x64 完成 68 条适用服务端规则的验收。PostgreSQL 19 临时实例从空库初始化当前 v1，正式宿主加载 ABI 8 原生桥接库。双宿主用例在同一台机器运行，通过实际 GNS 连接、票据和快照验证。家园按现有平面地图配置验收，首发保持关闭。

- 按 `test_postgresql.py` 的必过清单分批运行，125 个主服及平台用例和 9 个独立装配用例实际报告 `PASS`。首次汇总中，资格回归保留的匹配票进入下一用例。资格回归补上正常取消请求后，同库连续两轮通过，再以必过检查复跑通过。掉落重开用例已使用当前测试名纳入必过清单。[验收入口](../../server/scripts/test_postgresql.py)
- 主服、平台和独立示例的常规 Go 测试通过。C++ 模拟的 5 项 CTest 通过。C# 网络 SDK 通过预测、插值、回滚、断线恢复及消息契约测试。[网络 SDK 测试](../../client/network/Astra.Network.Tests)
