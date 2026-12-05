# 共享背包与附件邮件

玩家存档拥有背包、装备实例和钱包。建号时以账号在 `asset_backpacks` 绑定内部资产主键。选择不同角色时，查询、消耗、发奖和交易仍使用该账号的资产。玩法在当前账号、会话、席位或持久战果授权下取得绑定到事务的资产写入入口。[背包需求](../requirements/INVENTORY.md) · [游戏内邮件需求](../requirements/MAIL.md)

## 配置

启动 JSON 的 `gameplay.inventory.limits` 可按 `light_cone`、`relic`、`important`、`material`、`food` 覆盖默认格数。同类装备每件产生独立实例，材料和食物每种一格，单格最多 999 件。`gameplay.inventory.items` 按物品键声明类别，例如 `"quest-letter": { "category": "important", "protected": true }`。`protected` 用于限制重要物品的主动销毁。未声明的物品按材料处理。养成目录的装备注册类别和星级，直接声明的装备也可以填写 `rarity`。

同一部署的各节点使用相同的背包配置。启动时将配置登记到数据库，资产写入时使用登记生效的规则。改小格数后当前库存保留，继续新增该类格子要先腾出空间。仍在库存或未过期附件中的物品保留既有类别。主地图的地面掉落和采集点只配置材料，每份地面掉落须能放入一个空格。[启动配置](CONFIGURATION.md#背包与货币)

## 玩家接口

以下入口从已认证的游戏会话取得账号。背包写操作在同一事务重新验证会话和账号状态。

| 方法和路径 | 行为 |
| --- | --- |
| `GET /v1/player-save/inventory` | 返回 `items`、`equipment`、各类 `categories` 的已用格和上限、以及 `currencies` 余额。装备列表按实例返回 ID、物品键、类别和等级。 |
| `POST /v1/player-save/inventory/destroy` | 提交 `item` 和 `quantity` 销毁指定数量，或提交 `equipment` 销毁单件实例。必填 `Idempotency-Key`。销毁装备时在同一事务清空引用它的角色装备槽。 |
| `GET /v1/player-save/mail` | 每页至多 50 封，按最新先返回。使用上一页最后的邮件 ID 作 `before` 查询更早的邮件。每封邮件含纯文字 `title` 和 `body`，可带一个适用于全部附件的 `expires_at`。 |
| `POST /v1/player-save/mail/{mail}/claim` | 整封附件能容纳时一次入账，返回 `items` 与 `currencies`。容量不足返回 `inventory_full`，原封保留。必填 `Idempotency-Key`，同键重试返回首次成功的结果。 |
| `DELETE /v1/player-save/mail/{mail}` | 剩余有效附件全部领完后可删除，成功返回 204。 |

余额用 PostgreSQL `NUMERIC(20,0)` 存储，账号背包每个币种最高为 `uint64` 最大值。JSON 中的余额、带符号流水变动、邮件 ID 和附件数量用十进制字符串传输。背包物品件数仍是 JSON 整数。容量不足返回 `409 inventory_full`，销毁数量不足返回 `409 inventory_quantity_missing`，受保护物品返回 `403 inventory_item_protected`，邮件还有附件时返回 `409 mail_has_attachments`。

## 发放与恢复

任务、成就、宝箱、直接战果和秘境及 Boss 领奖使用直接发放。容量足够时整份入账，回执返回 `items` 及 `currencies`。任何一项容量不足时整份寄送，回执在 `mail` 返回邮件及附件明细。背包、流水、邮件、玩法结果和成本在同一事务提交。地图采集及地面拾取逐份检查容量，失败时保留采集机会或掉落对象。唯一重要物品在背包和待领附件合计判定。

五星光锥、五星圣物、货币和重要物品长期保留。其余附件从寄出起有效 30 天。有两种期限时，各用一封邮件。期限保存到邮件记录。运行维护和邮件接口按该期限处理过期。运营的 `by_mail` 补发沿用相同的分封规则和审计事务。[运营资产接口](BACKEND.md)

溢出邮件可以按发放来源使用 `gameplay.inventory.mail_templates` 中的 `title` 和 `body`，例如 `quest` 对应任务奖励。运营补偿请求使用 `by_mail: true`，可以同时提交 `mail_text` 的 `title`、`body`。运营台在勾选通过游戏内邮件发放后提供这两个字段。标题限 100 字符，正文限 2,000 字符，支持换行。分封使用同一份正文，原请求重放保存的邮件内容。

当前 v1 的账号档案在 `game_data.player_save.backpack` 保存账号的余额、库存、装备实例、邮件内容与待领附件。恢复保留装备实例 ID、邮件内容和附件有效期，邮件由目标账号取得新 ID。此版使用由当前 v1 初始化的空开发库。[数据与归属](DATA.md) · [共享背包和附件 PostgreSQL 验收](../../server/game/inventory_postgres_test.go)
