# 持久化数据协议 v1

Go 通过 `database/sql` 和 pgx 访问 PostgreSQL。Astra 首次连接空库时，在同一事务安装当前 v1 的平台组件、玩法表和登记信息。不同宿主通过 PostgreSQL advisory lock 串行检查并初始化。对已有表的库，启动只检查当前结构，发现旧结构或缺表即报错。开发期结构有变时，把配置指向空库再启动，账号、角色和运营数据由当前入口重新生成。[平台组件与空库验收](MODULES.md) · [玩法建表 SQL](../../server/game/migrations/)

## 玩家存档

Astra 每个玩家账号只有一份存档。`player_saves.account_id` 对应该账号的主角、最近游玩的永久世界、续玩地图 `resume_map_key`、玩家累计经验、满级转换的余数、世界当前档和最高解锁档、下次可调整时间及最近出场角色。`player_main_worlds` 记录该存档已解锁世界各自的安全落点。注册和运营开通在同一事务建立账号、主角、默认编队、起始世界、出生位置、新手教程、默认资料卡和体力。初始世界等级为 1。

`player_formations` 为每份存档保存 1 至 8 套常用配队。每套有 1 至 3 个有序的自有角色实例。写入在存档行锁内限制总数，并保留一个出战队。装备槽由角色存档持有。秘境的临时选人在入场或准备时解析到本趟的战斗数据，并随该次席位、准备队伍或匹配提案保存。在场改队使用房间确认的阵容修订，较旧的检查点不能覆盖它。最近出场角色及个人血量随房间检查点或正常离场提交。账号导入把常用配队成员映射到新存档的角色实例。[秘境队伍规则](../requirements/DUNGEONS.md#秘境队伍)

`player_profiles` 保存资料卡外观、签名与生日月日，`player_profile_unlocks` 保存外观解锁，`player_showcase` 按 1 至 9 号槽位保存角色引用。资料卡用平台账号 ID 和展示名。`player_profile_renames` 保存改名请求键、内容和结果版本，同一事务扣除背包道具。账号档案导入公开外观及解锁，展示位转换为恢复后的角色 ID。

`player_stamina` 保存账号整数余额、不到一点的恢复进度和上次结算时间。`player_stamina_restorations` 保存已提交的道具恢复回执。兑换在同一事务更新体力、发奖与领取记录。账号档案保存余额和结算基准，导入后仍可按经过的时间结算。

`player_character_affinity` 保存角色的好感经验。`player_affinity_grants` 按角色和权威战果或家园操作去重。`player_affinity_device_use` 记录账号对某世界地图装置的下次可用时间。账号档案保留累计好感经验，恢复到新账号时重映射角色 ID。[角色好感度](CHARACTER_GROWTH.md#好感度与公开详情)

`player_shop_exchanges` 按账号与请求键保存已兑换商品及到账回执。扣款、库存、流水、溢出邮件和回执同事务提交。任务道具扣减的流水键包含任务、尝试、节点与道具，跟随节点及奖励一起提交。[商城和任务道具](GAMEPLAY_DESIGN.md#商城兑换)

| 内容 | 数据归属 |
| --- | --- |
| 主角和已获得的角色 | 角色实例属于账号，模板提供初始属性。等级和装备属于角色实例。 |
| 物品与货币 | 资产模块保存持有量和变更流水。 |
| 个人世界 | 世界 ID 属于账号，共用地图内容。机关和遭遇完成按世界、地图保存。`exploration_collection_states` 按世界、地图和节点记录主人宝箱的已开状态、采集世代和刷新时间。`exploration_guard_refreshes` 按世界、地图和稳定出生键保存普通守卫的最近死亡及到期时间。 |
| 角色位置 | 以世界、角色、地图为索引，保存三个坐标。进房时读取该角色在对应世界的保存位置。 |
| 续玩和复活 | `player_character_vitals` 保存角色实例的当前血量，`player_revival_unlocks` 按世界、地图和信标保存首次解锁时间及最近到访时间。玩家存档的最近信标从这些记录得出。 |
| 任务 | `player_quests` 按玩家和任务保存接取、进入资格、参与、节点、目标计数和完成记录。`attempt` 标识本轮任务，确认退出主线或放弃后重接会取得新值。可保存变化的临时任务世界通过 `world_id` 关联，失败后的 `retry_room_id` 记录待交还席位的房间。`reward_receipt` 与完成记录、背包和资产账本一同提交，保存到账金额、道具及时间，作为界面提示和账号归档的依据。`player_main_quest_runs` 保存主线所属的永久世界和参与时间段。`player_quest_defeats` 按战果去重，并用战斗发生时间检查支线是否暂停。 |
| 通行证与成就 | `player_stat_counts` 按账号、事件种类、地图和来源保存累计值。`player_stat_events` 通过账号、事件种类和权威事件编号的摘要去重。`player_objective_progress` 保存通行证和限时目标的进度、已达成目标的完成时间，以及成就的实际奖励领取回执。账号档案保留累计值、目标进度和领取回执。 |
| 秘境组队 | `dungeon_parties` 保存入口世界、地图、房间代次和本趟实例编号。`dungeon_party_members` 记录被邀请账号和实际确认入场的角色。运行中的怪物与场景变化留在挑战实例。后台核对实例退役，临时组队记录在结束一天后清理。 |
| 秘境奖励 | `dungeon_completions` 保存本趟通关的权威代次、tick、时间、当时的发放配置和结果摘要。`dungeon_reward_claims` 按房间和角色保存领取资格及入账时间。兑换消耗、奖励和个人回执共用一笔事务，资产流水用同一回执 ID 对应。 |
| 好友关系 | 社交模块按账号保存好友与请求。 |

客户端可从同一份存档切换已拥有的角色，也可作为访客进入其他玩家的世界。Astra 采用自动保存和继续游玩。通用平台的云存档槽独立选装。[玩家入口](ACCOUNTS.md#注册和试玩开通) · [个人世界](PLAYER_WORLDS.md) · [玩家存档需求](../requirements/PLAYER_SAVE.md)

账号导出保留永久世界、尚未结束的任务世界、本人在这些世界的坐标、信标解锁与到访时间、宝箱与采集节点的进度和仍生效的守卫冷却。世界保存房主的 `visit_policy` 来访档位。导入为目标账号重新关联世界和角色 ID，并按当前主线恢复临时来访限制。历史奖励流水保持归档用途。

## 角色数据

角色行的 `save_data` 是以下形式的 JSON 对象。

```json
{
  "format_version": 1,
  "data": {
    "level": 1,
    "attributes": {
      "max_health": 200,
      "move_units_per_tick": 80,
      "attack_damage": 10,
      "attack_range": 1000
    },
    "positions": {"arena": {"x": 480, "z": 0}}
  }
}
```

`format_version` 选择解码器。当前解码器读取版本 1 并要求 `data` 为 JSON 对象。具体字段由角色模板和玩法定义。房间加载前，Go 适配器按相应协议将持久角色投影成模拟初值。属性值遵循 [Simulation 属性协议](../simulation/PROTOCOL.md)，实时消息遵循 [Protobuf 网络 v1](../network/PROTOCOL.md)。

演武场从相应地图键读取整数位置，并把存档中的整型基础属性传给 C++。缺省基础属性使用玩法模板默认值。角色没有该地图的位置时使用该席位的起点。血量当前值、Buff、前摇和冷却属于当前演练，新入场和演练重置都按基础属性重新初始化。演练重置使用地图起点。

运行中的席位保存最后完成的权威 tick 投影。Go 每十秒尝试保存变更，并在主动离房、重连窗口到期、关闭房间和有序停服时保存最终位置。保存成功后释放角色占用。多节点写入同时校验席位、宿主租约和实例标识。玩法只合并自己负责的地图位置，角色属性及其他地图数据保留。宿主突然退出时可以恢复最近一次成功保存的位置。

PostgreSQL 的 `save_version` 和 HTTP 的 `revision` 是同一个并发修订号。匹配现有修订号的写入成功后加一。当前开发阶段的角色存档始终以 v1 格式建立。正式开服后的格式变更按本页末尾流程执行。

邮箱找回表 `password_resets` 保存账号、重置码的 SHA-256 摘要和有效期。重置成功时，改密、清除该账号所有重置码与撤销旧 HTTP 会话在同一事务中完成。登录发放会话前重新核对当前密码记录，保证改密和登录并发时的顺序。

`reward_outbox.payload` 同样包含 `format_version: 1` 和 `data`。以下是一个完整的奖励任务。

```json
{
  "format_version": 1,
  "data": {
    "id": "arena-room-id.000000000000002a.180",
    "source": "battle",
    "notification_kind": "battle_reward",
    "count_win": true,
    "room": "arena-room-id",
    "epoch": 42,
    "tick": 180,
    "mode": "arena",
    "characters": [
      "character-id"
    ],
    "gold": 25,
    "item": {
      "key": "arena-medal",
      "quantity": 1
    },
    "occurred_at": "2026-11-28T00:00:00Z"
  }
}
```

`epoch` 和 `tick` 为无符号 64 位整数，转换工具需要保持整数精度。`occurred_at` 是微秒精度的 UTC RFC 3339 时间。奖励 ID 最长 118 个字节，可使用 ASCII 字母、数字、下划线、连字符或点。演练将房间 ID、16 位十六进制 epoch 和十进制 tick 以点分隔形成这个 ID。

玩法提交 `RoomReward` 时给出稳定的奖励 ID、房间、epoch、tick、模式、发生时刻和收件角色。玩法选择金币和道具、账本来源、通知类型及是否记胜。通知类型留空可静默发放。演练将同一次击倒归成一笔奖励，使用 `battle` 账本来源、`battle_reward` 通知，并为各获奖者记一次胜场。

`reward_outbox` 持久保存完整 v1 意图，与 `room_reward_results` 中的赛果摘要一同登记。相同 ID 和内容可以重试，同 ID 的资产、收件人或记分策略不一致时返回冲突。交付事务一次提交适用的模式、赛季和赛事成绩，以及余额、背包、账本、各人的 `room_reward_receipts` 和可选的收件箱通知。`committed_at` 标记整笔结果已提交。失败后意图仍可重试，赛事关账前等待相关赛果完成。[意图登记](../../server/platform/services/rooms/results/reward_queue.go) · [记分与发奖事务](../../server/platform/application/settlement/rewards.go) · [赛事结算](../../server/platform/application/tournaments/settlement.go)

### 钱包与资产流水

钱包按币种键保存非零整数余额。键区分大小写，使用最多 64 个 ASCII 字母、数字、下划线、连字符或点。Astra 用 `asset_backpacks` 将账号的所有角色关联到同一资产归属，每个币种最高为 `uint64` 最大值。平台单独装配的角色钱包采用 10¹² 的余额上限和 64 个币种格。余额为零时移除该行。`GET /v1/characters/{character}/inventory` 返回十进制字符串格式的余额，例如 `{"currencies":{"gold":"25","festival-credit":"4"},"items":[]}`。C# 的 `CurrencyBalance(key)` 对缺失键返回 0。[账号背包和邮件接口](INVENTORY.md#玩家接口)

资产变动、收据和流水在同一 PostgreSQL 事务提交。`asset_ledger` 保存资产归属、来源、收据、道具增量和币种明细数量。子表 `asset_ledger_wallet_deltas` 保存每种币的有符号增量，大额变动可以在同一事务拆成多条。交易双方各留流水，交易价格和演练奖励使用 `gold`。运营端的流水 ID 和 `currency_deltas` 金额均以十进制字符串传输。对账用类型和键区分货币与道具，即使两者同名也分别合计。[运营对账](BACKEND.md#角色资产对账)

探索地图配置以 `layouts.json` 的 v1 结构为准。边界、障碍、守卫、营地与传送门都使用整数逻辑坐标，每格 1000 单位。地图边界和障碍矩形包含最小及最大坐标。每张地图最多配置 12 名守卫和 32 个障碍矩形。地图的 `capacity` 提供默认席位数，部署可按地图覆盖。传送门的 `arrival` 位于目标地图，入口与落点须可通行。子地图声明 `parent`，回程门指向该父地图。[内置地图](../../server/game/exploration/layouts.json) · [启动容量设置](CONFIGURATION.md#房间频率和容量)

每张探索地图可配置 `"record_grid": {"cell_size": 8000, "radius": 1}`。默认每个订阅格边长为 8 个地图格，玩家订阅以自己为中心的 3 × 3 个订阅格。`radius` 按订阅格计，允许 0 到 8。格子向负坐标方向延伸。`Space` 区分独立的网络空间，一个空间内的区块可以包含多个高度。传送交互同时检查门是否在玩家的订阅格内、玩家是否进入门的交互半径。若只订阅本格（`radius: 0`），走过格线才会发现和使用另一格的门。默认配置会提前订阅相邻格。[区块、空间与高度](../network/OPEN_WORLD_AOI.md#区块空间与高度)

地图目录可配置数千个传送门，按门的交互键查找。每房间的序列化地图初值预算为 16 MiB。整张地图的常驻区域记录预算可以在 `record_grid` 中设置 `max_records`（条数）和 `max_bytes`（字节）。省略或设为零时默认 65,536 条和 32 MiB。扩大地图的常驻预算时，每个席位的可见记录与分包预算独立生效。实时订阅和 PostgreSQL 存档各自有独立生命周期。[区域同步协议](../network/PROTOCOL.md#开放世界的区域订阅)

角色存档的 `experience` 保存到下一等级前的剩余经验，`breakthrough` 保存已完成的突破次数。`growth` 保存重复获得次数、命座、独立技能等级和装备槽引用。装备实例保存当前等级、锁定状态、实际吸收经验、突破与精炼。圣物实例还保存其获得时使用的词条配置。导入时检查同一实例只出现在一个角色的一个槽位。养成费用、属性、血量、资产流水和 `character_growth_actions` 回执同事务提交。房间内的养成和食物效果都更新阵容修订及 `player_formation_room_projections`。食物扣减、生命值、`player_character_buffs` 的绝对到期时间与 `player_food_actions` 的回执在同一事务提交。地图位置和其他角色字段由各自的写入入口维护。[房间养成](CHARACTER_GROWTH.md#房间权威与失败重试)

每件 `exploration_drops` 以来源房间、epoch、击倒 tick、目标、角色及物品键导出的编号作为收据。地面物体按世界、地图、个人归属和三维位置保存，查找与领取使用当前地图的权威席位。领取时物品、`loot` 资产流水和 `claimed_at` 同事务提交。重试同一已领取的掉落返回收据与当前的角色成长状态。

正式林地在公开击倒前将该 tick 的个人掉落意图提交到本节点持久日志，包括房间、地图键、权威位置、已确定的受益角色、奖励内容和到期时间。后台将已就绪的同类意图合批写入 `exploration_drops`。最多 128 行用单条多行 `INSERT` 原子提交，更大批次在显式事务中分段写入。相同编号重试核对角色、位置、物品、数量、来源房间、地图和到期时间，并保留已领取状态。事务完成后才从日志移除。节点在两者之间退出也可安全重试。

个人地面掉落归原房间实例，查询和领取同时检查领取者、房间、epoch、世界、地图和到期时间。重连或原地接管沿用同一个实例和掉落。新实例按当前战斗生成自己的一批掉落。维护任务分批清除已过期且未领取的行，已领取行留作结算证据。[宿主日志配置](CONFIGURATION.md#宿主和传输)

`world_boss_rewards` 用战果 ID 保存所属世界和地图、来源房间、三维位置、空间、截止时间和冻结的奖励模板。`world_boss_reward_claims` 在战果事务登记击杀时每个合格账号，以账号和战果为唯一键。领取事务锁定该回执并确认地图范围与时限，提交扣体力、奖励、流水和领取时间。维护任务分批移除已到期且无人领过的奖励点，有成功记录的奖励点为原请求保留回执。 [Boss 兑换接口](GAMEPLAY_DESIGN.md#账号体力与大世界-boss)

`world_states` 以账号和持久玩法作为唯一归属。`id` 是持续世界的编号，`format_version` 为 1。`state_data` 必须是 UTF-8 编码的 JSON 对象，原始 JSON 和 PostgreSQL JSONB 文本的大小上限均为 32 KiB。世界创建时 `revision` 从 1 开始，每次写入须匹配当前修订，并递增一次。创建运行实例时按登记的模式读取当前存档。每个世界有一个顶层房间，个人世界的子地图房间可以共享该世界 ID，并留在同一个宿主。宿主租约过期后，另一节点可以重新打开保存的世界。[世界存档写入归属](ARCHITECTURE.md#持久数据的写入归属)

个人远征另存访客授权、当前恢复席位和角色在各地图的位置。世界 JSONB 收录按地图索引的共享机关和关键遭遇完成标记。`exploration_encounter_awards` 按世界、地图、遭遇和受领角色存一份发放回执。世界完成标记、整份奖励与资产流水共享提交事务。地面掉落的成功回执在 `exploration_drops` 的 `claimed_at`、`level_after` 和 `experience_after` 中同时保存。[个人世界数据合同](PLAYER_WORLDS.md)

`storage_objects` 以集合、账号和键唯一标识一个 JSON 对象，`format_version` 当前为 1。`revision` 是每次写入生成的修订字符串。条件修改与删除按完整主键和旧修订执行。重建同一个键会取得新的修订，之前的写入请求无法覆盖重建数据。分页按区分大小写的对象键向后读取。

`POST /v1/storage/batch/read`、`POST /v1/storage/batch/write` 和 `POST /v1/storage/batch/delete` 接受 `{"objects":[…]}`，每项指定 `collection` 与 `key`。每批最多 64 项，并受 32 KiB 请求体上限约束。读操作可对公开集合提供 `owner_id`，同一对象只返回一次，缺失对象省略。写入包含 `value`，无 `revision` 时仅创建，否则按修订更新。删除要求 `revision`。读写响应使用 `objects`，删除返回 204。写删先校验所有项目的集合权限，随后在同一 PostgreSQL 事务内修改对象及索引。一项修订冲突会回滚全批，客户端需重新读取当前修订。

受信服务端 Go 调用可使用 `Store.PutStorageObjectsWithRetry`。回调读取一次快照，提交前验证声明的全部键，含只读依赖和此前不存在的对象。观察到对象变化才回到回调重算。回调在事务外执行，可以重复调用，需遵守传入的取消上下文并避免外部副作用。最多允许八次重试，以五秒上下文为预算。提交结果不明确时返回数据库错误，由调用方进行核对。

`Store.MultiUpdate` 供受信服务端同时修改账号昵称、带修订的存档对象和索引、具名钱包和账本。每批最多 64 项。钱包项指定角色、币种和非零有符号增量，同一角色和币种只能出现一次。调用方先完成授权并提供稳定的 `RequestKey`。账号、对象、余额、账本和成功收据在同一事务提交。相同键和等价内容重试会返回第一次的存档修订和各币种的变更前后余额，同键异内容返回冲突。任何一项失败都会撤销整批。玩家使用自己的只读钱包入口，玩法从 Go 调用组合事务。[跨宿主事务验收](../../server/platform/backend/multi_update_postgres_test.go)

单个存档对象默认继承集合权限。受信 Go 可以通过 `StorageWriteRequest.Policy` 或条件写 `SetStorageObjectPolicy` 为对象进一步收窄权限。对象可以只对所有者可读、只对服务端可读，或仅允许服务端写。策略变更生成新的修订，单读、批读、列表和索引查询均按对象权限过滤，批写批删在同一事务重新检查权限。

可信 Go 可以在读写引用中用 `backend.SystemStorageOwner`（`@system`）保存系统拥有的对象。系统对象固定为服务端读写，玩家的精确查询、批量读取、列表和通配索引都无法取到它。每个集合的系统对象使用独立的 64 项配额。系统对象与玩家对象共享索引，账号归档只采集该账号拥有的对象。

### 运营存档管理

运营台「存档」支持按集合、账号 ID、对象键跨账号查找。列表和索引命中提供对象标识、修订及策略，点进详情可复制数据库中的 JSON 文本。页面用原始文本编辑和提交，保留超出 JavaScript 安全整数范围的数字。选择集合后，可对已提交的索引定义执行单字段查询，或使用「组合筛选与排序」添加必选和备选条件、指定首要和次要排序字段。数值查询保留输入的十进制精度。

| 路径 | 权限与行为 |
| --- | --- |
| `GET /v1/admin/storage/collections` | 列出获准查看的注册集合、操作能力、玩家权限与已提交索引。 |
| `GET /v1/admin/storage/objects` | 可组合使用 `collection`、`owner_id`、`key` 三个精确过滤条件，用响应的 `next` 作为下一页的 `after`。每页默认 32，最多 64。游标绑定筛选条件。 |
| `GET /v1/admin/storage/objects/{collection}/{owner}/{key}` | 精确读取有权访问的对象、修订、策略和 `value_json`。 |
| `POST /v1/admin/storage/{collection}/query` | 可用 `owner_id` 约束归属，省略时查所有获准查看的拥有者。请求沿用玩家接口的索引条件、组合筛选、排序与分页结构，查询使用数据库中已提交的集合索引。未声明索引返回 404。 |
| `PUT /v1/admin/storage/objects/{collection}/{owner}/{key}` | 提供 `revision`、JSON 对象 `value` 与 `reason`。持有 `storage.write` 时可选 `policy`，明确传空修订时仅创建。 |
| `DELETE /v1/admin/storage/objects/{collection}/{owner}/{key}` | `storage.delete`。提交对象当前的 `revision` 和 `reason`，删除成功时返回 204。 |

全局权限使用 `storage.read`、`storage.write` 和 `storage.delete`。带 `storage.moderate` 且获得集合授权的运营人员可查找该集合内的玩家对象，并按当前修订更新现有对象的值。创建、删除和修改策略使用全局写删权限。系统对象由具备全局存档权限的管理员处理。策略 `policy.read_access` 取 0（继承集合）、1（仅玩家所有者可读）或 2（仅服务端可读），`server_write_only` 控制玩家写入。更新时省略 `policy` 会保留原策略。

具备 `storage.grants` 的管理员，可在存档页管理较低权限运营账号的集合授权，也可调用 `GET /v1/admin/storage/grants/{account}` 或对 `/{collection}` 执行 `PUT` 和 `DELETE`。写入需要原因和 `Idempotency-Key`。授权覆盖目录、详情、索引、单项更新和批量导入。撤权跨宿主生效，原成功请求的重试也重新校验当前权限。索引续页按当前场景重新读取集合授权，游标绑定操作者、所有者筛选、有效权限范围和完整查询。[存档索引协议](BACKEND.md#通用存档集合) · [权限回归](../../server/platform/backend/operator_storage_scope_postgres_test.go)

写删都需要 `Idempotency-Key`。同一操作者复用原请求可查回原结果。原因须有 1 至 160 个字符，成功审计记录对象标识、原因及修订。操作收据记录请求摘要和结果修订。对象、索引、审计和收据一并提交。过期修订返回 409，运营台可重新载入最新对象后再核对及提交。[双宿主验收](../../server/scripts/postgres_operator_storage.py)

#### 批量导入

存档页可上传 JSON 对象数组或 CSV。每批 1 至 64 项，请求最多 2 MiB。JSON 每项提供 `collection`、`owner_id`、`key`、对象 `value` 和可选的 `policy`。CSV 首行为 `collection,owner_id,key,read,write,value`，其中 `value` 是标准 CSV 引用的 JSON 对象。两种格式都使用具名策略。`read` 可为 `collection`、`owner` 或 `server`，`write` 可为 `collection` 或 `server`。省略策略或在 CSV 同时留空两个策略列时，更新保留原策略，创建采用集合默认。`@system` 创建固定采用 `server` 读写。

`POST /v1/admin/storage/import/preview` 接收 `format_version: 1` 及 `objects` 数组或 `csv` 文本，返回各项目当前修订和 `preview_digest`。空修订表示创建，非空修订表示条件更新。`POST /v1/admin/storage/import` 再提交同一文档和顺序、对应的 `revisions` 数组、`preview_digest`、`reason` 和 `Idempotency-Key`，返回按输入顺序的结果修订。全局导入要求同时持有 `storage.import` 和 `storage.write`。集合授权只准更新获授集合内现有的玩家对象。

一个对象失去授权、修订不符或达到配额，整批数据和索引都回滚。成功时同事务保存结果和脱敏审计。跨宿主重试通过原请求键取回结果，对象值不会写入预览或审计。上传 JSON 在浏览器中使用原始文本，保留大整数。[双宿主导入回归](../../server/platform/backend/operator_storage_import_postgres_test.go)

### 账号云存档槽

该能力可供其他采用多槽云存档的项目选装。Astra 按账号保存一份玩家存档。[玩家存档](#玩家存档)

每个账号有 0 至 63 号可独立使用的槽位。内容可为 JSON 对象、数组、标量或 `null`，对象和数组最多嵌套 60 层。压缩后每槽最多 16 KiB，写入请求体最多 32 KiB。PostgreSQL 以 `json` 保存压缩原文，读写和归档保留整数精度。读目录按槽号升序返回 `slot`、`revision`、`updated_at`。账号注销时槽位随账号删除，账号归档可独立恢复全部槽位。[账号归档](ACCOUNTS.md#导入账号归档)

| 玩家接口 | 行为 |
| --- | --- |
| `GET /v1/save-slots` | 返回本人目录 `{"slots":[…]}`。 |
| `GET /v1/save-slots/{slot}` | 返回某个槽位的元数据和 `value`。槽位未创建或已删除时返回 404。 |
| `PUT /v1/save-slots/{slot}` | 提供 `value`。省略 `revision` 或传空字符串时只允许创建新槽。已有槽位须提供当前修订。 |
| `DELETE /v1/save-slots/{slot}?revision={revision}` | 按当前修订删除，成功返回 204。 |

创建和更新产生新的不透明修订，删除后再创建也发新修订。同一槽位的竞争写入只允许一个成功。遇到 409，重新读当前槽位后由应用决定如何处理差异。C# SDK 提供 `ListSaveSlotsAsync`、`ReadSaveSlotAsync`、`WriteSaveSlotAsync` 和 `DeleteSaveSlotAsync`。应用决定何时保存，房间进出和自动检查点沿用房间自己的持久化规则。[玩家接口回归](../../server/platform/backend/save_slots_postgres_test.go)

运营台从账号详情打开「云存档」。运营列表和详情对应 `/v1/admin/accounts/{account}/save-slots` 及其 `/{slot}` 子路径，使用 `storage.read`。详情提供精确保留数值的 `value_json` 文本。运营 PUT 使用 `storage.write`，显式提供 `revision`、`value` 和 `reason`。DELETE 使用 `storage.delete`，请求体为 `revision` 和 `reason`。写删以 `Idempotency-Key` 去重。审计记录槽号、原因和修订，归档正文只保存在存档本身。[运营双宿主回归](../../server/platform/backend/operator_save_slots_postgres_test.go)

`live_topics` 保存大厅、个人通知和匹配及聊天频道的变化修订。通知或聊天写入在同一事务增加相应修订。每个宿主集中读取当前订阅的修订。业务记录和历史从各自查询接口恢复。

`config_releases` 记录生效时间、稳定分桶比例、格式版本和 JSON 内容。发布由操作者与请求编号去重。`tournament_entries` 保存报名时间与胜场，身份和时序由数据库及权威战斗结果核对。赛事奖品使用 `tournament` 流水来源，关联同一个赛事编号。`platform_identities` 绑定平台身份与账号，`platform_purchases` 以渠道和订单编号记录已交付资产，流水来源为 `purchase`。

农场数据是 `{"plots":{"1":{"planter":"角色ID","ready_at":"UTC时间"}}}`，空地块不占记录。地块号为 `1` 至 `6`。播种时由 PostgreSQL 计算成熟时间，离线期间继续按这个时间判断。`farm_actions` 用世界、角色和请求编号唯一标识每次操作。收获在一次事务写入地块变化、修订、收据、道具和 `farm` 资产流水。重复投递返回已保存的收据及原入账物品。

匹配票据的 `payload.format_version` 也是 1。它记录发起人、请求条件、队员的账号和角色 ID、等级区间及已发放的 UDP 票据。排队记录的有效期为三分钟，已匹配记录随最早到期的入房票据过期。`batch_id` 在申请创建房间和预留席位前提交，其他节点重试时使用同一批次与建房幂等键。

## 开服后的变更顺序

1. 追加一份编号 SQL 迁移，例如 `00002_add_character_region.sql`，并将目标表结构版本随对应 Go 版本提交。保持迁移在事务内执行，先用相同 PostgreSQL 版本验证备份恢复与结构升级。
2. 如需改变存档语义，发布可同时读取旧格式和新格式的解码器，继续使用旧格式写入，直到所有写入进程都已认识新格式。
3. 开启新格式写入。对历史数据分批转换，按 `format_version` 和读取时的 `save_version` 更新，发生并发冲突时重新读取再转换。保留转换失败的角色标识和失败原因。
4. 老格式的数据清点完毕后，再移除兼容读写路径或清理旧字段。Protobuf v1 的字段号照常保留。
