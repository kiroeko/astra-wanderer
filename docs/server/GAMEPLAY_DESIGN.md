# 首版玩法服务端设计

本文记录当前试玩的接线、事务设计和验收。规则与代码归属见需求索引和玩法模块指南。[玩法需求索引](../requirements/README.md) · [玩法模块与数据归属](GAMEPLAY_MODULES.md)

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

在同一个检查点事务保存最近可控角色、`resume_map_key` 和该角色在自己永久世界的地图坐标。玩家在大厅换编队时，新领队继承这张地图的落点。安全点由 `player_world_safe_points` 按主世界和玩家保存，包含地图键及坐标。房间以角色存活、怪物威胁和实际位置决定是否更新，目标地图入场时优先写入首份检查点。Boss 战退出改用安全落点。服务端按当前地图与机关验证位置，需要安全返回时依次尝试安全点、可用信标和该世界起点。

客户端的「开始游戏」调用 `POST /v1/player-save/continue`，使用服务端选定的世界、地图和续接进度。[续玩规则](../requirements/PLAYER_SAVE.md#继续游玩)

家园开启时，房主在自己家园的权威检查点同时保留上次所在家园和该图位置。离线重登时，已签发的回程和进行中的限制活动优先处理，其余续玩恢复该家园。进入其他地图后更新续玩选择。访客的家园离场仍使用自己的出发世界，冒险编队生命值在家园期间继续保留。[家园规则](../requirements/HOME.md)

### 世界收集的所有权

在事件存档事务里裁决交互资格。世界宝箱由 `world_states.owner_id` 决定资格，领取状态的键是世界、地图和节点。采集点的当前世代和冷却在世界、地图和节点上共享。每世代只有一笔成功的领取与发奖，已提交的同一领取请求可以读回原回执。

服务端视图从同一份状态读取附近可见节点。访客可看到共享采集状态。掉线、换角色和地图重建沿用提交过的世代和冷却。过期时按服务端时间判断，遍历地图或模拟空区均无需维护倒计时。已发奖的回执继续保留领取者、资产键与时间。

可复位机关按地图和 `reset_group` 归组。当前有权操作组内物件的玩家可以在该图提交 `POST /v1/rooms/{room}/puzzles/{puzzle}/reset`，即使走不到原来的机关位置也能复位。整组状态和回执在一个世界修订内提交。室内外的房间按同一修订应用开关和碰撞，区内玩家从状态图读取变化。再次启用保留第一次启用时间和已发出的经验。宝箱、永久解锁和一次性交付由各自的写入入口保存。[谜题配置](CONFIGURATION.md#世界与任务)

### 普通怪刷新

记录变化的个人地图按世界、地图和稳定出生键保存普通怪的刷新时间。怪物被击败后，权威宿主通过现有结果链路在 PostgreSQL 登记到期时刻，和本次击杀的奖励记录一起提交。无掉落的出生点也可以配置刷新。新房在目录发布事务中读未到期的记录，按房间频率换算剩余 tick，离线期间计入冷却。首步数据随回放记录，区域需要计算时复用现有的按需加载。

同一个击杀结果重试复用原时间，临近关房的有序结果通过现有重开屏障结算。旧权威的延迟交付由已有的房间代次校验。使用整房检查点续跑时，从镜像恢复驻留怪的血量和剩余模拟 tick。首轮启用林地与石室的普通守卫，默认刷新间隔都是 120 秒。

## 主线与来访

普通主线在自己的永久世界按配置的地点交互进入。入口复核房间权威、角色、贴近交互点的已提交位置和访客席位。专用任务世界使用同一条主线的进入许可。新手教程在建号事务中自动进入。

查询开放地图的访客席位与暂停来访使用同一把世界行锁。开放地图还有有效访客席位时拒绝进入主线。进入时在同一事务中打开 `player_main_quest_runs` 的参与记录、暂停开放地图的访客准入，并使该范围内已经签发的访客权限凭据失效。完成主线或退出允许中止的主线时关闭记录，并恢复房主保存的来访偏好。[个人世界准入](PLAYER_WORLDS.md#访客与持久写入)

主线和支线进入、退出及节点完成共用玩家存档行锁。主线参与期间，支线视图显示 `paused` 并保留节点、计数和正在播放的对话。延迟战果以宿主记录的发生时间判断支线当时是否暂停。继续游玩恢复正在进行的任务场景，并返回已开始的动画对话节点。确认退出主线会更换 `attempt`、重置节点及击杀记录、退役私人任务场景，然后解除来访与支线限制。教程只能通过完成来解除限制。[任务事务回归](../../server/game/player_progression_postgres_test.go) · [退出和重置回归](../../server/game/quest_rules_postgres_test.go)

击杀型任务同时核对事件发生时的参与区间、任务尝试、世界和节点。离场后迟到的战果仍按原区间判定。重新参与开启新区间，节点推进或整次尝试结束后停止接受原节点事件。[迟到击杀验收](../../server/game/quest_participation_postgres_test.go)

任务专属地图首次入席记录自己世界的出发地图和坐标。完成任务可以使用 `completion_return`，未配置时使用出发位置。主动退出返回出发位置。落点和任务结算一起提交，原场景退出后以普通续玩接口取得目标地图的席位。同图教程结算将落点加入活动更新，由房间移动角色并推进运动修订。发布中断时，重新入场读取已经提交的回程落点。主线专属秘境仅在权威通关结果入账后推进任务节点，原场次结束后重新挑战读入场前节点。[任务场景和回程联测](../../server/game/native/spatial_dungeon_windows_test.go)

永久世界的开放地图可设为所有人可申请、好友可申请、好友可直接加入或禁止来访。房主和访客均须达到玩家等级 5，房主解锁时默认允许好友申请。同一个房主最多同时审批一条申请，提交时固定 20 秒期限。批准在同一事务下登记持久过图任务，宿主释放原席、保存首次离开自己世界的位置，再使用房主有效安全点签发目标票。`world_visit_ready` 通知到达后，原会话可用 `GET /v1/player-save/world-visits/current` 取得票据。主动回程用 `POST /v1/player-save/world-visits/current/return`。档位变更保留已入场访客，主线暂停来访或明确撤销权限时继续使用主动清退规则。[审批期限回归](../../server/game/world_visit_rules_postgres_test.go) · [双宿主来访联测](../../server/game/native/world_visit_moves_windows_test.go)

新来访使用房间宿主发布的在场状态，已有来访允许在房主原席的恢复期限内继续。宿主终止来访时，在同一事务写入结束原因并发布席位变更。访客收到 GNS 离场原因后取得自己的回程席位，使用最初记录的出发坐标，位置不可用时重新选择安全点。来源已释放而目标拒绝入场时，原过图任务转为安全回程。[来访规则](../requirements/WORLD_VISITS.md) · [回程联测](../../server/game/native/world_visit_moves_windows_test.go) · [房主在线判定验收](REQUIREMENTS_GAPS.md#01-房主停在大厅时仍能接待新访客)

目标签票后尚未抵达时，`/world-visits/current` 和继续游玩会复核与原票绑定的席位许可。撤权后在原交接中登记回程落点并签发回程票。房主改变开放档位后，已抵达的访客沿用原来访许可。[签票后撤权与双宿主回归](../../server/game/native/world_visit_moves_windows_test.go)

家园使用独立的持久世界和席位。房主可以禁止来访、开放好友直接进入或只接受好友申请。主线进入和野外客席取消只检查主世界，家园继续按自己的策略运行。编辑写入与家园席位、当前会话及房主的编辑授权在同一事务复核。[家园准入](PLAYER_WORLDS.md#家园准入)

家园家具由玩法层保存。摆放和收回使用角色的共享背包，库存、流水、布局与请求回执同进同退。访客家具引用当次来访凭据。连接在恢复期限内可以接原席，来访失效时数据库在同一个事务解除引用，家具归房主。玩家存档导出家园档位及房主已拥有的布局。[家园家具](PLAYER_WORLDS.md#家园家具)

## 双设备接管

新设备先验证密码，再确认是否接管当前登录。确认时在同一事务签发新会话、撤销旧会话，并重新绑定有效席位及待完成的来访和秘境回程。宿主在 tick 边界更新已入场席位的恢复凭据，或轮换尚未使用的票。来访和秘境回程各自记录目标签票及实际抵达。旧设备收到会话替换通知后回到登录页。[登录与接管接口](ACCOUNTS.md#双设备接管) · [回程规则](../requirements/COMMON_RULES.md#目标世界和落点)

已断线席位沿用原恢复期限。宿主崩溃后，恢复者读取持久的凭据摘要，更新检查点中的续接凭据后再发布房间。原席已结束时，客户端按存档续玩。验收覆盖双 Godot 客户端的取消和确认、进行中的多人战斗接手，以及原宿主强停后续接新权威。[双 Godot 验收](../../server/game/native/game_device_windows_test.go) · [真实多人秘境验收](../../server/game/native/world_lifecycle_windows_test.go) · [真实宿主故障验收](../../server/game/native/authority_failover_windows_test.go)

## 任务来源和玩家目标

守卫战果记录地图、稳定出生键、发生时间和贡献角色。任务按该账号当时已进入的节点、地图和出生键计数。无奖励的守卫也可以推进任务。专用任务地图可以配置自己的怪物组。机关目标核对当前世界已经持久化的指定机关，地图回收后依然沿用这些进度。

3D 永久世界把命中贡献记到实际参与的席位，并随模拟检查点保存。恢复后另一位玩家完成最后一击时，两人的贡献均可推进相应任务。[3D 检查点回归](../../server/game/native/spatial_expedition_test.go)

专用任务地图的每个节点可声明当前启用的守卫出生点。切换节点时，任务进度和房间应应用的策略在同一 PostgreSQL 事务提交。结束或退出专用任务地图时，同一事务记录关闭要求。宿主优先立即应用，并在请求断开或暂时超时时补发。新宿主从检查点恢复后重新核对最新策略，旧回执无法覆盖更新的房间状态。正在关闭的任务房会拒绝再次入场。区块按需激活本阶段守卫，停用的守卫保留已有生命值和位置，结束其尚未落地的近战动作。上阶段的迟到战果不能推进新节点。[存档与投影故障验收](../../server/game/quest_guard_stages_postgres_test.go) · [阶段切换及检查点验收](../../server/game/native/expedition_guard_stage_test.go) · [GNS 联测](../../server/game/native/world_lifecycle_windows_test.go)

任务的活动范围和换人限制绑定房间席位。主动或阵亡切换角色时，新的受控角色继续遵循该席的最新任务修订。[切人交错回归](../../server/game/native/formation_expedition_test.go)

任务秘境复用普通秘境的权威通关判定与失败时限。可以在当前节点进入该账号的单席房间，沿用出战编队和配装。每场从满血开始，场内的生命值独立于主世界。通关事件先写房间宿主持久效果队列，再由有权结算该房间的战果事务核对账号、任务实例和当前节点。任务完成、配置解锁、背包、到账回执与房间退役要求一起提交。失败后的退场保留任务节点，旧房间交还席位后即可重新挑战。下一场拥有新的临时世界 ID，上一场迟到的事件无法完成这一场。[3D 私人秘境与发奖联测](../../server/game/native/spatial_dungeon_windows_test.go)

任务交付和资产发放使用同一个 PostgreSQL 事务。容量足够时整份奖励入包，容量不足时整份按有效期分封寄送。成功后 `reward_receipt` 返回入账明细或寄送邮件及时间。客户端可用任务键与 `attempt` 去重。重连或异步通关后通过 `GET /v1/quests` 查询同一回执。[发奖事务回归](../../server/game/quest_rules_postgres_test.go) · [直接发放与邮件](INVENTORY.md#发放与恢复)

节点的道具条件以账号背包实存为准。达成节点目标后，服务端在同一事务先核对全部条件，再扣减配置为消耗的道具、推进节点并发放奖励。同一尝试已完成的节点可以重试并读取当前结果。任务秘境在入场和通关结算时都检查背包。挑战期间缺失道具时保留该节点，让玩家补齐后重新挑战。[道具核验、扣减与回滚回归](../../server/game/shop_quest_items_postgres_test.go)

| 操作 | 服务端合同 |
| --- | --- |
| `GET /v1/quests` | 返回任务状态、当前节点、`attempt` 和解锁条件。未达等级或区域条件显示 `locked`。已发奖的任务返回 `reward_receipt`。 |
| `PUT /v1/quests/{quest}` | 再次核对解锁条件并接受任务。配置为 `on_accept` 时同时进入。 |
| `PUT /v1/rooms/{room}/quests/{quest}/participation` | 以当前席位的已提交位置核对入口。首次交互接取可以省略 `attempt`，已有任务时客户端发送当前 `attempt`。 |
| `DELETE /v1/rooms/{room}/quests/{quest}/participation` | 发送 `character_id` 与 `attempt`。确认退出主线再带 `confirm_restart: true`。 |
| `PUT /v1/rooms/{room}/quests/{quest}/steps/{step}/dialogue` 或 `complete` | 发送 `character_id` 与 `attempt`。交互目标还需匹配 `interaction_key`。任务秘境的完成由房间结果提交。 |
| `POST /v1/quests/{quest}/enter-world` | 发送 `character_id` 与 `attempt`，核对当前节点后取得私人任务场景的入场凭据。 |

## 成就与通行证

玩法在确认探索及秘境击杀、采集或开箱、机关激活、任务完成和秘境通关时记录账号统计。统计和事件去重在同一笔数据库事务提交。同一账号的多名出战角色在一次击杀中共享一份贡献进度。击杀使用战斗贡献名单，秘境通关使用成功当时的可领奖名单，彼此独立。房间通过持久效果队列交付战果，数据库暂时不可写时由队列重试。剧情期间照常消费符合条件的事件。[事件回归](../../server/game/player_objectives_postgres_test.go) · [3D 联机回归](../../server/game/native/spatial_dungeon_windows_test.go)

带玩家等级门槛的行为目标使用 `player_level_milestones` 核对发生时间。正常经验与突破使玩家升级时，在结算事务中记录当时达到的等级及时间。归档恢复带上这些时间。事件即使延迟到达，仍按发生时的活动时段和等级资格判定。已达成的限时成就在关闭后仍可领取。[等级门槛回归](../../server/game/player_achievements_postgres_test.go)

永久成就直接读取历史累计值、玩家等级或已拥有角色数。等级与角色数使用已经提交的存档。活动目标以事件发生时间和配置窗口决定是否累计。新增永久成就可立即用已保存的数据判断资格。配置前已经达标的成就可以显示为可领取，领取时登记完成时间。若秘境把成就设为解锁条件，达标即可进入。[目标配置](CONFIGURATION.md#成就与通行证)

以下接口需要当前玩家会话。

| 接口 | 结果 |
| --- | --- |
| `GET /v1/player-save/achievements` | 返回成就条件、当前计数、奖励及 `in_progress`、`claimable` 或 `claimed` 状态。 |
| `POST /v1/player-save/achievements/{achievement}/claim` | 成就键从路径取得。成功返回 `key`、实际发放的 `reward` 和 `claimed_at`。同一账号重试同一成就会收到已提交的回执。 |
| `GET /v1/player-save/objectives` | 同时读成就和通行证目标。 |

领取在事务里锁定账号、会话和共享背包。库存、资产流水、溢出邮件和成就回执一起提交。未达标返回 `409 achievement_not_unlocked`。已领取的成就保留实际到账及寄送内容，账号导出和导入保留该回执及累计统计。[并发领取与档案验收](../../server/game/player_achievements_postgres_test.go)

## 背包与邮件

玩家以账号查看共享库存、装备实例和钱包。Godot 试玩的背包页支持主动销毁、查看邮件、领取附件和删除已清空的邮件。任务、宝箱及秘境的反馈使用到账回执显示实际到账和寄送内容。[配置、接口和验收](INVENTORY.md)

## 商城兑换

| 接口 | 契约 |
| --- | --- |
| `GET /v1/player-save/shop` | 列出当前开放的商品、价格和奖励配置。 |
| `POST /v1/player-save/shop/{offer}/exchange` | 带 `Idempotency-Key`，一次购买一份商品。返回扣除的币种、金额、到账和寄信明细。 |

确认兑换时锁定当前会话及账号背包。币种扣款、流水、发放与账号回执共用一个事务，金额支持完整的 `uint64` 精度。再次提交同一账号、同一请求键和商品返回同一回执，换商品时返回冲突。启动时用背包定义核验奖励类别，配置了唯一重要物品的商品会被拒绝。容量不足时整份奖励通过邮件交付。[商城配置](CONFIGURATION.md#商城兑换) · [并发与回滚回归](../../server/game/shop_quest_items_postgres_test.go)

## 地面拾取与背包确认

Godot 收到服务端发来的掉落后根据交互范围提供拾取操作。按拾取后显示确认中的反馈，回执成功才显示获得物品并刷新背包。服务端核对席位、世界、地图、掉落归属和容量，同一掉落重试返回原结果。被拒绝时客户端提示原因并重读附近的掉落。开箱和采集的预览条目使用原有节点回执确认。 [掉落交互](../requirements/EXPLORATION_REWARDS.md#怪物掉落) · [双客户端验收](../../server/game/native/expedition_seam_windows_test.go)

同一按键有多个掉落候选时，试玩客户端先检查到掉落点的遮挡，再选择最近可达的一份。近战自动瞄准优先选当前攻击距离内且无遮挡的敌人，命中仍以服务端结算为准。

### 掉落资格和有效期

守卫倒下时记录已入同一世界的席位，包含其他地图、有效重连席及阵亡角色所在的席位。普通守卫的分档表以一次击杀为单位抽取，用同一结果给名单上的每名玩家生成一份地面素材。概率和数量使用开战时锁定的档。后入场的玩家从下一次击杀开始参与分配。掉落的视图按世界、地图和空间筛选，拾取核对真实席位、个人归属、期限和容量。到期前再次进入同一地图可以继续拾取已有的一份，未领物品到期后分批清理。

普通怪的 `direct` 奖励和关键遭遇奖励在战果入账时直接发给对应玩家。直接奖励、库存和流水与战果使用同一事务。关键遭遇可指定仅最后一击者领取。房主宝箱和固定单件采集奖励走节点事务，奖励随本次开箱或采集回执一起确认。临时地图按各自的活动或任务配置发放奖励。[个人世界掉落](PLAYER_WORLDS.md#关键遭遇和个人掉落) · [实例与入账回归](../../server/game/exploration_loot_instance_postgres_test.go)

## 玩家资料卡

玩家资料以账号 ID 为公开索引。登录用户名和邮箱存放于平台身份模块。下面的资料卡读取使用公开展示名、外观、签名、生日月日和展示柜。自己的编辑视图另返回已解锁外观列表。角色详情复用自身成长视图中的角色数据、装备和属性计算。[玩家资料卡需求](../requirements/PLAYER_PROFILE.md)

| 方法与路径 | 规则 |
| --- | --- |
| `GET /v1/player-profiles/{player}` | 登录玩家按公开玩家 ID 读资料卡。 |
| `GET /v1/player-profiles/{player}/showcase/{character}` | 读指定展示柜角色的只读详情。 |
| `GET /v1/player-save/profile` | 读自己的资料卡和外观解锁列表。 |
| `PATCH /v1/player-save/profile` | 修改传入的外观和签名，填写一次生日，或提交新的九格 `showcase` 排列。空字符串清除头像框、称号或相应展示位。 |
| `PATCH /v1/accounts/me` | 提交 `display_name`、上次读到的 `revision` 以及 `Idempotency-Key`。名字实际变化时扣一件改名道具。 |
| `PUT /v1/admin/accounts/{account}/player-profile/signature-reset` | 有资料写权限的运营人员提交 `reason` 与 `Idempotency-Key` 后重置签名。 |
| `PUT /v1/admin/accounts/{account}/player-profile/cosmetics/{kind}/{item}` | 使用同一运营权限、原因及幂等键发放已注册外观。 |

扣道具、更新显示名和记录回执在同一事务完成。运营走已审计的资料修改入口。账号档案保存外观解锁与展示柜，导入时将展示位重映射到新存档角色。[资料卡、运营与重试回归](../../server/game/player_profiles_postgres_test.go)

## 玩家经验与世界等级

玩家经验归账号存档。任务完成、采集或开箱及机关激活可以配置 `player_xp`，沿用各自的持久收据和事务，重试只加一次。玩家等级按累计经验和已完成的等级突破得出。七个突破任务各自核对门槛，完成后在同一事务应用已积存的经验、解锁并使用下一档世界等级、重开 24 小时冷却。升到 60 级后的溢出按配置换成账号货币。任务和宝箱在折算完成后，以该次操作的整份结果判断入包或邮件。折合不满一单位货币的经验留到后续兑换。[整份结算](../requirements/COMMON_RULES.md#成功结算)

房主手动选择最高解锁档或低一档。改档事务先锁住该账号的永久世界，再查看访客席位与可调整时间。预留或已入场的有效客席都会挡住改档。重复提交当前档只读取结果，不延长冷却。位置和生命值保存只改续玩数据，账号档案会记录等级和冷却。[数值配置](CONFIGURATION.md#玩家等级和世界等级) · [事务验收](../../server/game/player_world_level_postgres_test.go)

永久世界的权威守卫在每次开战时按当时的世界档位和已连接席位数锁定生命、伤害和掉落档位。平面探索在首次追击、有效近战起手或投射物命中时锁定。三维探索在守卫首次命中玩家或首次被命中时锁定。区块唤醒只准备守卫。休眠和检查点保留交战值，刷新后的下一场重新取值。分档随机奖励由服务端确认。拾取时由客户端检查交互范围，服务端按地图、掉落资格、有效期和库存裁决。[冷区与检查点回归](../../server/game/native/expedition_scaling_test.go) · [三维属性与反击回归](../../server/game/native/spatial_campaign_test.go)

首次开房从世界房主的存档读取档位和修订，随第一拍记录。任务、采集物、机关奖励与手动改档在提交后向已开的地图发送修订。宿主每秒合批补读以覆盖发送中断，迟到修订不能覆盖新档。成长记录归玩家存档，房间仅保存开始新遭遇所需的投影和当前战斗的已锁定值。[数值配置](CONFIGURATION.md#开放世界遭遇强度)

### 角色养成

角色消耗账号背包里的材料和金币升级、突破。养成读取角色实例和策划费用，要求脱战的命令由当前房间裁决。写入与资产回执同一事务提交，已入场的玩家收到最新属性。账号经验由任务和世界事件直接累计。[养成接口与生效顺序](CHARACTER_GROWTH.md) · [独立角色与共享背包回归](../../server/game/growth_postgres_test.go)

角色获取根据同一模板的累计次数处理。首次创建 1 级实例，后续六次各发一份专用命座材料，从第八次开始发出一次抽取所需道具和指定积分。获取与命座提升各有独立回执。第八次的故障注入验证了扣费、次数、到账和回执一起回滚，并发同键重试只发一次。[角色获取与命座回归](../../server/game/growth_postgres_test.go)

每个角色在存档的 `growth.equipment` 保存自己的一套装备槽。值引用账号背包中的装备实例。角色成长、正式入场和公开详情读取这套装备。销毁装备与清空角色槽位共用一笔事务。常用配队只保存名单，在存档行锁内限制最多八套，并要求有一套出战。[配装、材料与档案回归](../../server/game/growth_equipment_postgres_test.go) · [配队上限回归](../../server/game/formation_lineups_postgres_test.go)

`PUT /v1/rooms/{room}/formation` 提交入场角色 `character_id` 和已保存的 `formation_id`。可带 `character_ids` 一起调整这套常用队的有序成员。房间先核对仇恨锁定、意外复活、退场和养成中的权威状态，并准备本次变更。随后数据库在同一事务提交阵容、修订和待发送投影。提交后房间应用新阵容。提交失败时释放准备，投递中断时按同一修订补投。旧检查点受配队修订校验。切换出战队保留角色在本房间内的血量和冷却。[在场换队验收](../../server/game/native/spatial_campaign_windows_test.go)

击杀时，权威房间记录贡献席和符合仇恨参与条件的出战名单。开放世界的平面和三维房间跟踪怪物实际锁定的席位，最后一个锁定解除时立即脱战。仇恨范围外的命中可以定档，击杀好感只给符合条件的出战名单。名单中的自有角色获得同量经验，包括当前待命的成员。每个角色和战果入账一次，试用角色跳过。经验在第 8 级的门槛处封顶，达到条件时登记账号外观解锁。平面近战在前摇、离场前的命中和回放中沿用原输入编号。[好感度与档案回归](../../server/game/character_affinity_postgres_test.go) · [平面动作归因回归](../../server/game/native/planar_melee_origin_test.go)

当前操控角色阵亡后，战斗服在下一拍沿编队顺序切到下一名存活角色，原角色按退场规则继续保留自己的战斗因果。锁定主动换人的地图也执行这条规则。客户端用权威状态区分等待接手和全队阵亡，复活交互只在全队倒下时开放。[阵亡接手回归](../../server/game/native/formation_expedition_test.go)

普通攻击、战技和大招各自保存养成等级，共用该角色的逐级费用。命座加成在准备入场、脱战养成和战斗恢复时从养成等级统一计算。每条成长线的伤害增益作用于其配置的动作。探索技能随角色获得，地图可按该技能配置采集或开箱条件。[技能配置](CHARACTER_GROWTH.md#作者配置) · [技能事务回归](../../server/game/growth_skills_postgres_test.go)

## 信标安全区、存档和队伍复活

启用信标和独立怪物禁区都提供怪物防护。平面按圆形区域，三维按 XYZ 和逻辑空间。信标回血还校验可达范围。在范围内即时恢复出战角色，退场中的角色按各自位置判断，后台角色随当前角色判断。普通防护区只提供保护。[数值配置](CONFIGURATION.md#重生信标) · [模拟复验](../../server/game/native/formation_revival_test.go)

系统信标配置发布即生效。手动解锁事务写入当前世界文档的 `revival_unlocked`，房间投影在修订更新后启用该信标。属于主世界的到访事件按玩家、世界、地图和信标记录，使用权威 tick 的发生时间处理迟到的重复通知。房主与访客各自更新记录。[存档顺序和档案恢复回归](../../server/game/world_beacons_postgres_test.go)

全队阵亡时快照提供十秒后的 `revive_at_tick`。主动确认或到期都走权威复活，已阵亡的原席新连接将本次复活提前。新入场的全队阵亡存档也恢复满血。任务地图和教程按场景选信标。主世界先查玩家自己的记录，访客再查房主最后解锁的信标，最终回退到起始信标。原来访失效时沿用来访出发点。跨图沿用持久席位交接，自动过图先记请求，再给原登录会话发布可领取的新票通知。

意外恢复由房间检测获准位置命中 `recovery_hazards` 触发，期间暂停该角色移动并返回自己的世界安全点。受影响的角色恢复到 20% 最大生命并向上取整，编队其他成员保持各自的血量。[复活接口](PLAYER_WORLDS.md#客户端接口) · [跨地图、复活计时和教程联测](../../server/game/native/world_revival_windows_test.go)

## 秘境组队和回程

本世界组队由房主在永久地图的秘境入口发起，服务端为同世界受邀者发布 `dungeon_party_invite` 通知。受邀者接受时复核开放时段、解锁和领奖额度，通过后可在该主世界任意地图准备，也可从已启用的家园场景准备。准备成功后锁定自己的秘境编队。房主确认入场前可以移出队员，确认后保留本趟名单。公开匹配在同一个提案内收集每名玩家的准备确认，全员确认提交后分配场次。提案接受确认期间，可以用 `accept: false` 撤回自己的准备，修改编队后重新确认。退出排队仍走现有取消接口。单人、本世界组队和公开匹配统一校验解锁、领奖额度和编队。 [秘境玩法定义](../requirements/DUNGEONS.md) · [配置](CONFIGURATION.md#活动与特殊玩法入口)

待答邀请期限为 20 秒，队伍和通知返回 `invite_until`。同一账号的待答邀请在 PostgreSQL 串行签发，发起请求的重试沿用原期限。`DELETE /v1/dungeon-parties/{party}/membership` 在开场前拒绝邀请或退出准备队伍，房主调用时结束整队准备。

任务进度、已加入的秘境准备、公开匹配提案和房间席位使用同一份玩家活动准入规则。正式进入的判定在玩家存档锁内进行，排队票在同一事务内转为匹配提案。入场前须先离开原地图的秘境，会在这个交接期保留一条有期限的入场记录。成功时在持久席位写入事务中消耗记录，失败或到期时释放。队员仍能续接的席位继续占用活动名额。[共用活动名额](../requirements/COMMON_RULES.md#一次只参加一项限制活动的玩法)

准备事务按人解析本趟出战角色，读取自有角色身上的装备或试用角色的策划属性。本世界队伍和公开匹配分别保存本趟已确认的战斗属性。重复确认沿用第一次的结果，撤回准备后再确认时重新解析。房主开局在取得队伍锁后读取名单，已提交的撤回会阻止开局。分房跨宿主时，房间节点用匹配批次、秘境及账号精确读取准备结果。入场单独读取自有角色的当前血量，同世界过图优先使用源房间的权威血量。单人场次在预留席位时把已解析的阵容传给宿主。

单次队伍选择省略时使用当前出战队。传 `formation_id` 可选一套常用队，或传 `slots` 临时选人。每项用 `character_id` 选择自有角色或用 `trial` 选择开放的试用角色。服务端把名单按顺序填入开放的位置，并插入秘境的 `locked_slots`。可传 `active` 指定最终名单中从零起算的初始操控角色。选队只影响这次秘境，常用配队仍从玩家存档读取。[秘境队伍配置](CONFIGURATION.md#活动与特殊玩法入口)

入场确认后共享一份加载期限，默认三分钟。客户端完成入场场景后，通过当前连接发送 `SceneReady`。普通心跳用于跟踪快照，重连会取得新的基线并重新确认加载。当前分配名单全部就绪才允许移动和开打，等待期间敌人休眠。超时取消并送回已入场的队员。活动开放截止时关闭新入场和未确认的排队、准备，已确认的场次继续加载，直到本趟入场期限或活动统一清场期限。[同世界联测](../../server/game/native/dungeon_party_windows_test.go) · [公开匹配联测](../../server/game/native/dungeon_readiness_windows_test.go)

本世界实例由入口地图的宿主持有。队员从当前地图请求入场。当回执引导至个人地图时，客户端先接入该地图，再从新的席位请求入场。若队员已在入口图但离得较远，宿主将他移动到入口并通过权威快照确认。离开主世界前的席位检查点记录当前可用安全点，同一请求重试可取回原票。单人和公开匹配在分配时记录出发世界，并在签发新票前完成源席检查点。回程使用该世界中本人的安全点，来访资格失效或房主离线时改走自己的主世界安全点。秘境内允许在本趟编队切人，机关和交互目标可用 `switch_to_slot` 指定存活角色切换至该位。自有角色的血量沿用，试用角色的血量和使用时间留在本趟，回程恢复原世界编队。

| 玩家接口 | 用途 |
| --- | --- |
| `GET /v1/activities` | 返回活动、秘境配置和本世界队伍人数上限。 |
| `POST /v1/activities/{activity}/enter` | 提交 `play: "solo"` 开始单人，可附 `lineup` 选队。用 `"multiplayer"` 排公开队列，在匹配确认时选队。 |
| `PUT /v1/activities/{activity}/unlock` | 消耗确认到账的资源解锁，或读已解锁的任务／事件条件。 |
| `PUT /v1/rooms/{room}/dungeons/{activity}/unlock` | 在配置的永久地图入口交互解锁，可同时消耗资源。 |
| `POST /v1/matchmaking/tickets/{ticket}/confirmations/{confirmation}` | 提交 `accept: true` 确认匹配，可附 `selection` 选队。秘境确认期间可用 `accept: false` 取消准备。 |
| `GET /v1/dungeon-parties` | 查看当前玩家参与的本世界邀请和开局状态。 |
| `POST /v1/rooms/{room}/dungeon-parties` | 提交 `character_id`、`activity`、`entrance` 和 `guests`。用 `Idempotency-Key` 重试邀请。 |
| `POST /v1/dungeon-parties/{party}/accept` | 受邀者接受邀请，通过资格校验后才能确认准备。 |
| `PUT /v1/rooms/{room}/dungeon-parties/{party}/ready` | 提交 `character_id` 和 `ready`。准备时可附 `lineup` 选队。取消准备后可重新选择。 |
| `DELETE /v1/rooms/{room}/dungeon-parties/{party}/members/{account}` | 房主在准备阶段移出队员。 |
| `POST /v1/rooms/{room}/dungeon-parties/{party}/start` | 全员准备后，房主提交 `character_id` 确认入场。 |
| `PUT /v1/rooms/{room}/dungeon-parties/{party}/enter` | 本趟已确认的玩家提交 `character_id` 取各自的入场票。 |
| `PUT /v1/rooms/{room}/activity-exit` | 提交 `character_id` 取得回程票。同世界交接可以重取原票，安全回程暂不可用时返回 `503 dungeon_return_pending`，可对原场次重试。 |
| `DELETE /v1/rooms/{room}/members/{character}` | 主动退出秘境并应用同样的全队或单人离场规则。响应无回程票，需取票时使用上一项。 |

## 秘境通关与个人奖励

战斗目标消费权威模拟中的守卫击杀。剧情点和机关使用 `PUT /v1/rooms/{room}/dungeon-objective`，提交 `character_id` 和 `objective`。机关可以额外传 `active` 指定目标写入值，省略时开启。所有配置机关的当前状态同时满足目标才算解开。`dungeon_run.mechanisms` 返回当前状态。平面交互验证距离和地图遮挡，3D 入口、交互和领奖验证 XYZ 距离、所属空间和保护范围。挑战时限从开打起算，截止 tick 达成目标仍算通关。通关当拍移出敌人并清理其待结算攻击，持久效果队列提交结果和个人领奖资格。[模拟回归](../../server/game/native/dungeon_combat_test.go) · [3D 联测](../../server/game/native/spatial_dungeon_windows_test.go)

通关当拍仍在席位上的存活编队获得个人领奖资格，包括仍保有原席的断线玩家。鬼魂和只拿到入场票的预约席位无领取资格。奖励资格提交后开放领奖点，三分钟从资格落库时起算，取活动统一清场时间与该期限中的较早者。场内 `GET /v1/rooms/{room}/exploration` 的 `dungeon` 返回同一个截止时间和个人奖励。玩家到点调用 `PUT /v1/rooms/{room}/dungeon-reward`，提交 `character_id`。消耗资源、发奖、计一次领奖额度和记回执共用同一笔事务。重复提交返回原回执。[领奖事务回归](../../server/game/dungeon_rewards_postgres_test.go) · [延迟落库验收](../../server/game/native/dungeon_lifecycle_windows_test.go)

## 账号体力与大世界 Boss

`GET /v1/player-save/stamina` 返回按当前时间补算的体力余额、自然上限、每日恢复量及适用的下次恢复时间。新账号按当前阶段有初始满体力。`POST /v1/player-save/stamina/restore` 提交 `item` 及 `Idempotency-Key`，消耗一件已到账道具，保存恢复结果及回执。自然恢复、道具恢复和两类领奖共用账号余额。每次扣减在事务内先结算已过去的时间。[体力配置](CONFIGURATION.md#玩家资料卡与体力) · [阶段和恢复回归](../../server/game/player_stamina_test.go)

配置了 Boss 奖励的守卫在倒下时按世界、地图和击杀编号保存兑换模板、位置和该世界的账号名单。`GET /v1/rooms/{room}/exploration` 在 `boss_rewards` 返回当前视野和空间内可兑换的个人奖励点。每个奖励点开放 60 秒。客户端调用 `PUT /v1/rooms/{room}/boss-rewards/{reward}` 并提交 `character_id`。首次兑换检查有效席位、存活角色、同空间三维距离和地图交互可达性。资源扣减、奖励发放及回执一次提交，成功后默认直接入包。已兑换的请求从有效席位重试时返回原回执。[Boss 兑换回归](../../server/game/world_boss_rewards_postgres_test.go)

Boss 在最后一人领完或奖励点过期后再等待 10 秒刷新。创建奖励点时一并保存出生点的刷新时刻，最后一次领取可在同一事务内提前这个时刻。房间收到对应击杀的刷新信号后从出生点恢复满血，旧信号无法刷新下一轮。关房期间仍按数据库时间推进，重开时恢复剩余时间。[Boss 联测](../../server/game/native/world_boss_windows_test.go)

## 食物与战斗效果

食物和已配置的技能从同一目录解析效果。食物单独声明允许的场景、战斗状态和队伍目标。共用效果支持即时回血、复活、限时攻击和减伤。叠层分别计时，到上限刷新最早一层。互斥组取最高优先级，同优先级按先施加者。被压制的 Buff 继续计时。随角色保存的食物 Buff 记录绝对到期时间。每步模拟使用宿主采样的时间判断是否有效，等待使用入场票、房间停顿和续跑都沿用原期限。技能的场内效果按房间 tick 推进。[食物规则与接口](../requirements/FOOD.md) · [回放](REPLAY.md)

房间在 tick 内核对食物目标并临时保留该角色的信标恢复次序。信标先完成复活时，食物检查失败并保留库存。食物先取得资格时，其他目标照常恢复，当前目标在提交后应用效果并解除保留。道具消耗、生命值、Buff 和回执共用事务。失败时释放保留，成功后按修订补投。过图在复制实时状态前应用待投影效果，离线恢复从已提交的生命值和到期时间继续。相同请求键读回原回执。[事务回归](../../server/game/food_postgres_test.go) · [信标竞争与共用效果联测](../../server/game/native/character_effects_windows_test.go) · [三维联测](../../server/game/native/food_windows_test.go)

## 秘境团灭与离场

编队当前角色倒下后自动切换到存活角色。个人全队倒下时进入观战状态。所有出战编队倒下时整场失败。探索读接口的 `dungeon_run` 返回 `phase`、阶段截止 tick、当前交互目标、观战标记和失败或回程原因。阶段依次使用 `preparing`、`fighting`、`failed` 或 `cleared`，到期进入 `returning`。Godot 在整场失败时显示「确定」，服务端在失败十秒后走同一回程流程。[Godot 失败和回程验收](../../server/game/native/testdata/godot-dungeon-failure.gd)

本世界组队的房主在加载或挑战时主动退出会通知全队回程。房主断线保留原席并由服务器继续推进，重连期满只释放他的席位。领奖期间每人可独立返回。三种入场方式均按实际入场前的世界回程。访客的原世界无法返回时使用自己世界的安全点。安全回程在释放原席前记录，源房关闭后仍可重试。设备接管与秘境来源、待完成回程一起重新绑定到新会话。后台使用当前绑定的会话与目标世界准入完成回程，按席位唯一约束阻止旧回程挤掉新房间。宿主在模拟循环外执行过图、存档与关闭。[回程需求](../requirements/DUNGEONS.md#秘境掉线与返回) · [回程与重连联测](../../server/game/native/dungeon_party_windows_test.go) · [单人、匹配与回程补办](../../server/game/native/dungeon_lifecycle_windows_test.go)

## 首轮验收

- 用第二个 HTTP 节点进入同世界的副地图并完成剧情，再移动、离场、重登。新的 GNS 基线返回离场时的位置和血量。真实库回归也覆盖访客安全返回、换编队、编队复活和账号档案恢复。[世界生命周期联测](../../server/game/native/world_lifecycle_windows_test.go) · [存档事务回归](../../server/game/player_progression_postgres_test.go)
- 同一世界的两个玩家并发采集，只有一次成功入账。赢家重试取回原回执。失败回滚后另一玩家能领取同一世代。换角色、重开地图和独立世界的状态各按所属世界读取。双人签名 GNS 联测核对房主宝箱、访客采集和持久机关。[采集事务回归](../../server/game/exploration_collections_postgres_test.go) · [双人联测](../../server/game/native/personal_puzzle_windows_test.go)
- GNS 连接击倒普通守卫后离场并重开，确认冷却内守卫未出现，到期后从配置点满血刷新。真实库测试覆盖击杀重投与掉落写入失败后的回滚，模拟回归核对检查点恢复剩余 tick。[击杀结果回归](../../server/game/expedition_encounters_postgres_test.go) · [检查点回归](../../server/game/native/expedition_encounter_reset_test.go)

服务端和平台常规 Go 测试以及 Godot C# 编译已通过。Windows 可以使用临时 PostgreSQL 和签名 GNS 重跑首轮联测。

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/bridge/Release/astra_native.dll --client -- ./game ./game/native -run '^(TestPostgres(WorldCollectionClaimsHaveOneOwnerAndGeneration|PlayerSafeReturnPersistsDefeatedFormation|WorldBeaconsUseAuthoritativeVisitOrder|PersistentWorldScopesRoundTrip|PersonalWorldSharedDoorAndResourceRefresh|ProductionWorldLifecycles|OrdinaryGuardRefreshCommitsWithDrops)|TestExpeditionInheritedCooldownSurvivesCheckpoint)$' -v
```

## 主线和拾取验收

主线用例通过真实 GNS 席位进入访客世界，在访客离开前后分别尝试进入主线。完成剧情后核对来访开关，另一组 PostgreSQL 用例检查支线计数和延迟战果。拾取用例同时运行两个 Godot 进程，用数据库锁暂停奖励入账。正常视图的移动、待确认背包和结算后的材料使用都有断言。

```powershell
$env:ASTRA_TEST_GODOT_EXE = 'C:/public/Godot_v472/Godot_v4.7.2-stable_mono_win64_console.exe'
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --native server/out/bridge/Release/astra_native.dll --client -- ./game ./game/native -run '^TestPostgres(QuestNodesAndDefeatsSurviveReentry|ProductionWorldLifecycles|GodotExpeditionPursuitAcrossOneRoomSeam)$' -v
```

本轮更新当前 v1 初始表。试玩新版本时，把配置指向空 PostgreSQL 库，宿主启动时直接按当前定义建表。[持久化数据规则](DATA.md)

## 玩家资料、进度与奖励验收

- 真实 PostgreSQL 回归覆盖默认资料与公开字段、外观解锁、生日只设一次、运营审计、改名耗材与重试。装备回归核对不同编队、秘境和公开详情的属性，以及销毁和档案导入。[资料卡验证](../../server/game/player_profiles_postgres_test.go) · [角色配装验证](../../server/game/growth_equipment_postgres_test.go)
- 等级门槛验证涵盖保留经验、按顺序完成七项突破、八档世界等级、改档冷却和满级货币折算。体力和奖励回归覆盖分阶段积攒体力、奖励入账失败后整笔回滚、重复扣费防护，以及 Boss 资格到期和未参战玩家的资格。[等级验证](../../server/game/player_world_level_postgres_test.go) · [体力验证](../../server/game/player_stamina_test.go) · [Boss 验证](../../server/game/world_boss_rewards_postgres_test.go)
- 正式宿主与 GNS 验收使用两名世界玩家。开战后调整世界等级，原守卫继续按锁定档为两人生成等量奖励，直发条目各入一次背包。Boss 兑换在不同宿主读到同一体力余额，后进房者领不到旧场奖励。C# 跨宿主用例验证配队读写、改名收据及改名时保留原 GNS 席位。[世界战斗联测](../../server/game/native/world_combat_windows_test.go) · [C# 跨宿主联测](../../client/network/Astra.Network.Tests/AccountProfileChecks.cs)

正式验收脚本要求新增 PostgreSQL 回归实际报告通过。新资料卡、体力和 Boss 奖励点提供服务端接口，游戏内专用界面与正式怪物掉落表随之后的客户端及内容接入。[验收脚本](../../server/scripts/test_postgresql.py) · [启动配置](CONFIGURATION.md#玩家等级和世界等级)
