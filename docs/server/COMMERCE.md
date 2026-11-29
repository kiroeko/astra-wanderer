# Steam 退款、订阅与权益对账

Steam 负责付款和周期扣款。Astra 读取渠道交易，管理发给角色的资产、账号的订阅权益以及运营处理记录。订单、订阅付款、报表游标和待处理差异保存在 PostgreSQL。多个宿主共用同一数据库，可以接续停机节点留下的工作。[Steam 付款与订阅](https://partner.steamgames.com/doc/features/microtransactions/recurring_billing) · [渠道验单与发货](BACKEND.md#平台身份与订单验单)

## 启动配置

在 `server/configs/config.local.json` 配置 `steam.enabled`、`app_id` 和有微交易权限的发布商密钥 `web_key`。同一个数据库绑定到首次使用的 Steam 应用及支付环境，之后填入不同 App ID 或尝试切换正式与沙箱时，宿主会拒绝启动。使用 Steam 沙箱时设 `steam.sandbox` 为 true，并使用独立数据库。身份票据仍由 Steam 用户认证接口验证。[Steam 沙箱](https://partner.steamgames.com/doc/webapi/ISteamMicroTxnSandbox)

| 字段 | 作用 |
| --- | --- |
| `steam.products` | 一次性商品和角色发货规则。金额使用含税的渠道最小货币单位。 |
| `steam.subscriptions` | 按 Steam 数字商品 ID 注册订阅计划。每项填写 `currency`、含税 `amount`、`entitlement`、`period` 和 `frequency`。 |
| `steam.reconciliation_from` | 首次拉取的 RFC 3339 UTC 起点。省略时从启动前 30 天开始。运营中以 PostgreSQL 中已有游标为准。需要覆盖历史订阅时，首次配置应早于最早要处理的付款。 |
| `steam.reconciliation_interval` | 平时轮询间隔，默认 `"1m"`，可设 15 秒至 24 小时。有新页可读时会提前继续拉取。 |

例如订阅条目 `"2001": {"currency":"USD","amount":499,"entitlement":"supporter","period":"month","frequency":1}` 表示渠道确认每笔 499 美分扣款后，向绑定账号提供一个月的 `supporter` 权益。支持 `day`、`week`、`month`、`year`。同一个商品 ID 只能用于一种发放方式。已建立的协议保留原定价、币种和周期。执行 `check-config` 可核对沙箱、启用状态、计划数量和轮询配置，输出隐藏密钥。[统一启动配置](CONFIGURATION.md#可选游客邮件与-steam-服务)

## 退款与资产追回

运营在「渠道订单」里查看发货和资金结果。发生 Steam 退款、拒付或渠道判定的欺诈冲销时，服务核对原始买家、商品、金额和币种。对于已发放的单商品订单，已确认退款和资产逆流水在一个事务内提交。余额或道具不足时整笔留待追回，留有原收据、差异和重试入口。若冲销先于本服发货抵达，之后的迟到付款凭证无法发货。

需要发起退款时，由同时具有 `purchases.read` 和 `purchases.refund` 的人员在订单详情提交整单退款并填原因。后台先查原订单，记录发送意图后再调用 Steam。回复结果不明时持续查单，避免在渠道仍显示已付款时重复发起退款。如果宿主在记录发送意图和请求到达 Steam 之间退出，商户侧可核对并处理，Astra 会同步后续结算。订单权益状态以渠道证据为准，跨宿主重试只记一笔补偿流水。Steam 的 `RefundTxn` 退回原订单全额。Steam Store 的续订单可能只有交易 ID，商户侧退款由报表同步到对应订阅付款。[Steam 整单退款接口](https://partner.steamgames.com/doc/webapi/ISteamMicroTxn#RefundTxn) · [退款回归](../../server/platform/backend/platform_refund_requests_postgres_test.go)

## 订阅与权益

订阅申请和付款由 Steam 商店或发行方的 Steam 购买流程完成。已绑定的玩家可从 C# SDK 或 REST 查看、同步协议及取消自动续费。取消续费后仍可用到已支付期限。扣款成功会产生一个按协议周期计算的独立权益窗口。失败或处理中不会延长时长，退款或拒付撤销对应付款窗口，其他已付窗口按各自时间生效。自动过期以数据库时间计算。发货不会使用客户端自报的金额、商品或付款时间。[Steam 协议状态与扣款依据](https://partner.steamgames.com/doc/webapi/ISteamMicroTxn#GetUserAgreementInfo) · [C# 接口](../../client/network/Astra.Network/BackendClient.Platform.cs)

| 入口 | 用法 |
| --- | --- |
| `GET /v1/subscriptions` | 读取自己的当前权益、续费状态和付费区间，支持分页。 |
| `POST /v1/platforms/steam/subscriptions/{subscription}/sync` | 核对本人绑定的 Steam 协议。 |
| `POST /v1/platforms/steam/subscriptions/{subscription}/cancel` | 向 Steam 申请停止续费，查询并返回实际状态。 |
| `Store.HasPlatformEntitlement` | 玩法在服务端查询账号对具名权益的当前资格。 |
| `GET /v1/admin/platform-subscriptions` 及详情 | 运营读取协议、权益与最近付款。具有 `purchases.reconcile` 权限的人员可重新查询渠道协议，并留下审计。 |

## 渠道对账

后台拉取 Steam `GetReport` 的 `SETTLEMENT`。一批证据和游标在同一事务保存，宿主替换和渠道临时故障后可以从同一位置继续。系统识别重叠窗口中的重复证据，也能接收同一交易、同一时刻修正的证据。已付款的单笔订单若尚未选择角色兑换，会显示为待确认发货差异。报表不会替玩家决定奖励发给哪个角色。支付金额和道具回收分开核对。 [Steam 报表用途和字段](https://partner.steamgames.com/doc/webapi/ISteamMicroTxn#GetReport)

「渠道对账」展示最后拉取和成功时间、游标、积压和差异。余额不足、未发货或尚无法匹配的账号会后台重查。运营人员可以带原因和幂等键手动重试证据。退款、失败恢复和报表对账针对游戏内发放与撤销，资金到账和财务报表使用 Steam 的财务接口。[财务数据来源](https://partner.steamgames.com/doc/webapi/IPartnerFinancialsService)

本地验收使用模拟 Steam 商户和真实 PostgreSQL 双宿主。覆盖申请响应丢失、退款与重试、拒付、续费、取消、到期、同秒证据更正与数据库游标恢复。Steam 发行凭据和真实沙箱订单须由发行侧提供。[对账回归](../../server/platform/backend/platform_reports_postgres_test.go) · [订阅回归](../../server/platform/backend/platform_subscription_postgres_test.go)
