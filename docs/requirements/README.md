# 玩法需求

这里记录已经确认的游戏规则。每篇文档维护一个玩法专题，多个模块使用的规则通过链接引用。实现路径和数据归属见 [服务端玩法模块](../server/GAMEPLAY_MODULES.md)，接口和联调记录见 [首版玩法服务端设计](../server/GAMEPLAY_DESIGN.md)，配置字段见 [启动配置](../server/CONFIGURATION.md)。

首发是以 PvE 为主的三维开放世界，目标支持八人同世界协作。发布配置开放主世界、用到的附属地图和秘境。家园和独立小游戏属于后续版本。家园的已确认规则一并归档，供后续接入使用。[首版实现与验收边界](../server/FIRST_RELEASE.md)

已确认的规则归入下表对应的需求文档，多个模块共用的落点、数据和奖励规则可从共用规则查到。原始审阅记录保留确认过程，现行需求与服务端实现的差异、证据和验收条件统一见差异清单。[共用玩法规则](COMMON_RULES.md) · [原始需求核对记录](REVIEW.md) · [服务端实现差异清单](../server/REQUIREMENTS_GAPS.md)

首发仍需确定的产品边界、各模块验收状态和规则简化建议见 [首发玩法规则与验收复核](RULES_AUDIT.md)。

| 领域 | 需求文档 |
| --- | --- |
| 账号与玩家 | [账号与游戏会话](ACCOUNTS.md) · [玩家存档与续玩](PLAYER_SAVE.md) · [玩家资料卡](PLAYER_PROFILE.md) · [好友](FRIENDS.md) |
| 成长与战斗 | [玩家等级与世界等级](PROGRESSION.md) · [角色成长](CHARACTERS.md) · [角色装备](EQUIPMENT.md) · [常用配队与出战](FORMATIONS.md) · [实时战斗](COMBAT.md) · [阵亡与复活](REVIVAL.md) |
| 世界与玩法 | [世界与地图](WORLDS.md) · [世界来访](WORLD_VISITS.md) · [世界探索与奖励](EXPLORATION_REWARDS.md) · [任务](QUESTS.md) · [秘境](DUNGEONS.md) · [成就与通行证目标](OBJECTIVES.md) · [家园（后续版本）](HOME.md) |
| 资产与兑换 | [背包](INVENTORY.md) · [食物与 Buff](FOOD.md) · [游戏内邮件](MAIL.md) · [领奖体力](STAMINA.md) · [商城兑换](SHOP.md) |
