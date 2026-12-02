# 角色养成服务端 v1

角色实例保存等级、突破、命座、三项战斗成长线和一套装备。常用编队只保存名单。自有角色在大世界、秘境准备和资料卡使用这套配装，秘境试用角色使用该关的预设。角色升级会补满生命。换装、装备成长或消费已穿戴装备时，生命值只在超过新上限时下调。[角色需求](../requirements/CHARACTERS.md) · [装备需求](../requirements/EQUIPMENT.md) · [秘境准备](../requirements/DUNGEONS.md#组队准备与开场)

## 查询与写入

角色成长路径的前缀是 `/v1/characters/{character}/growth`。写入使用游戏会话和 `Idempotency-Key`。角色 ID 指向被培养的自有角色。材料使用 `{"key":"character-exp-large","quantity":1}` 这样的对象。装备请求中的 `instance` 是背包实例 ID。

| 方法与路径 | 请求与返回 |
| --- | --- |
| `GET` | 读取角色属性、成长进度、当前装备、好感、技能费用及已到账材料。 |
| `POST /experience` | 提交 `materials` 数组，可混用角色经验书。 |
| `POST /breakthrough` | 角色达到当前上限且符合玩家等级后突破。 |
| `POST /constellation` | 消耗一份该角色专属材料。 |
| `POST /skills/{skill}/upgrade` | 为指定成长线升一级。 |
| `POST /acquire` | 提交 `template`，按模板兑换费用获得角色，返回是否新建、实例 ID、累计次数和本次发放。任务奖励也可配置角色模板。 |
| `POST /equipment/craft` | 提交模板键 `item`，按配方制作独立装备实例。 |
| `POST /equipment` | 提交 `slot` 和实例 ID `item`。空 `item` 卸下装备。槽位为 `light-cone`、`relic-1` 至 `relic-6`。 |
| `POST /equipment/{instance}/upgrade` | 可提交同类别的经验材料 `materials`、用来消耗的同类别装备实例 `sources`，或同时提供两项。 |
| `POST /equipment/{instance}/breakthrough` | 光锥达到当前等级上限后，通过对应玩家等级门槛和素材费用提升上限。 |
| `POST /equipment/{instance}/refine` | 在 `sources` 中提交一件解锁的同模板光锥。目标按实际提高的精炼次数扣金币。 |
| `POST /equipment/{instance}/lock` | 提交 `{"locked":false}` 或 `{"locked":true}`。 |
| `POST /equipment/{instance}/destroy` | 销毁已解锁实例并清除其引用。 |

`GET /v1/player-save/inventory/equipment/{instance}` 可按账号背包中的任意受支持实例查看等级、已解锁的词条、培养费用，以及用它供给升级时的经验。升级至少要获得一级才扣费。一次跨多级时，金币按实际升过的等级合计。未到当前上限时保留余下经验。到达上限时按该类别的面额向下找零，取能够组成且不超过超额经验的最大值。返还材料按正常背包与邮件规则发放。

## 房间权威与失败重试

有保留或连接中的席位时，通过 `POST /v1/rooms/{room}/character-growth` 提交会改变战斗属性的命令。外层的 `seat_character_id` 是当前的入房角色 ID，内层 `character` 是要处理的账号角色，可以是候补。下面是一条房内升级请求。

```json
{
  "seat_character_id": "CURRENT_SEAT_CHARACTER",
  "change": {
    "character": "OWNED_CHARACTER",
    "operation": "experience",
    "materials": [{"key": "character-exp-large", "quantity": 1}]
  }
}
```

房间命令沿用相同字段。修改角色用 `experience`、`breakthrough`、`constellation`、`skill`。换装用 `equipment`。培养或销毁实例用 `equipment-upgrade`、`equipment-breakthrough`、`equipment-refine`、`equipment-destroy`，并在 `item` 填实例 ID。改锁、制作和角色兑换可在普通 HTTP 入口处理。运行中的秘境拒绝属性变更。确认准备时保存的属性用于该趟秘境，随后变更大世界配装不会改这份属性。

大世界宿主检查脱战、退场和在途攻击后暂缓该席输入，回传权威血量。服务端把材料、金币、装备、血量、回执和房间所需的新属性放在同一 PostgreSQL 事务。提交后由房间应用新属性，较旧的阵容检查点不能覆盖修订。返回 `503 character_growth_publication_pending` 时费用和结果已经入账，可能还在应用到房间。宿主会补发，客户端也可用原请求与原键重试。该重试不会再次扣费。

## 作者配置

创角模板位于 `gameplay.character_templates`。首发类型键为 `ice`、`fire`、`wind`、`lightning`，星级为 4 或 5。`level_attributes` 可给齐 1 至 80 级的属性。使用 `level_growth` 时，将各级增量叠加在初始存档属性上。`weapon_appearance` 是固定外观键。`breakthroughs` 按 10 至 70 级依次给出七组材料。

| 字段 | 含义 |
| --- | --- |
| `character_prices`、`light_cone_prices` | 各含 `"4"`、`"5"` 两组。每组用 `levels` 配 79 个经验与金币费用，用 `breakthrough_gold` 配七个突破金币费用。 |
| `relic_prices` | 79 个经验与金币费用。圣物无突破。 |
| `breakthrough_player_levels` | 角色与光锥共用的七个玩家等级要求。样例依次为 5、10、20、30、40、50、55。 |
| `experience_materials` | 每项含 `key`、`experience` 和 `track`，类别为 `character`、`light_cone` 或 `relic`。库存、任务和掉落使用对应物品键。 |
| `equipment` | 光锥模板含 `key`、`slot`、`rarity`、`element`、`material_xp`、突破材料和六阶精炼费用及增益。圣物在同编号槽位配置所属套装和各自的 `relic.main`、`relic.sub` 权重池。 |
| `relic_sets` | 每个套装定义 `two` 和 `four` 效果。同套达到四件时两档均生效。当前配置支持叠加属性及指定战斗动作的伤害增量。 |
| `duplicate_overflow` | 第八次起每次发出一个 `draw_item` 和 `points` 点 `currency`。此前每次重复获得发一份专属命座材料。 |
| `affinity` | 定义 8 个累计经验门槛和普通击杀的 `experience_per_kill`。地图上的 `guard_affinity_experience` 可按出生键覆盖，设为 0 时该怪不给好感经验。 |

上表字段在 `gameplay.growth` 下。可复制的启动配置与内置配置入口见下列链接。[启动 JSON](CONFIGURATION.md#玩法与角色) · [内置成长配置](../../server/game/growth_rules.go)

角色模板的 `skill_growth` 按顺序配置普攻、战技和大招，每项给 `key`、`name`、`action` 和 `damage_per_level`。普攻使用近战动作 1，战技与大招使用地图注册的投射物动作。普通箭等地图公共动作随地图开放。启动时检查每名角色在同一张地图上可用的公共与专属投射物动作合计最多两项，地图可给不同角色定义各自的动作。三项共用模板的九档 `skill_costs`。2、4、6 命固定给三项各加 2 级，模板的 `constellations` 可补充各阶的额外属性或动作增益。探索技能通过 `exploration_skill` 配置，角色获得时即有效。地图可使用 `requires_exploration_skill` 给采集物或宝箱设置条件，交互时检查当前操控角色的技能。

## 好感度与公开详情

怪物死亡时，宿主按伤害贡献记录参战席位和各席本次出战的自有角色。等量好感经验发给名单中的每个自有角色，包含候补。同一编队的试用角色跳过。击杀以房间、权威代次、tick 和怪物编号去重。经验在 8 级门槛封顶。家园启用后，地图可配置 `affinity_devices` 的位置、范围、经验和可选冷却。房内命令 `affinity-device` 的 `item` 是装置键，`character` 是自己的培养对象。

按模板配置 `affinity_unlocks` 中的等级、类型、键和可选内容。支持文字、语音、背景资料、账号外观和角色任务。账号外观进资料卡的解锁清单，任务在达到要求后才开放接取。公开资料卡通过 `GET /v1/player-profiles/{player}` 读取。九个可排序的展示位可按角色 ID 查询成长、当前装备、词条和已解锁资料。[公开资料卡需求](../requirements/PLAYER_PROFILE.md) · [好感与档案验收](../../server/game/character_affinity_postgres_test.go)

当前 v1 开发库由启动入口在空库初始化。新客户端按本页接口接入角色养成和装备展示。[持久化协议](DATA.md) · [真实联机回归](../../server/game/native/spatial_campaign_windows_test.go)
