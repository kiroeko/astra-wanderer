# Nakama 身份与商店适配器对照

以 Nakama `e33f5e72` 为基线。Astra 已能让**绑定过的 Steam 玩家登录，并把核验成功的单商品订单兑换到自己的角色**。Nakama 的 Steam 内置能力集中在登录、绑定和好友导入。Nakama 的购买和订阅能力主要来自移动商店及自定义 IAP 提供器。比较时要分别检查身份凭证、付款证据、入账和退款。[Astra 服务端](../../../server/platform/backend/platforms.go) · [Steam 核验](../../../server/platform/backend/steam.go) · [上游玩家接口][player]

## 身份来源

上游开放 10 个认证入口，每个均有对应的 `Link` 与 `Unlink`，另有 2 个显式好友导入入口。下表的“按渠道”指启用该发行渠道后才需要外部凭据和联调。开发机上的源码能证明调用方式，真实商店是否认可应用及凭据仍需沙箱或渠道测试应用验证。[认证入口][auth-api] · [绑定][links] · [解绑保护][unlink] · [Go 模块方法][go-auth]

| 身份来源 | 固定版本 Nakama 的实际机制 | Astra 当前边界及判断 |
| --- | --- | --- |
| Email | 邮箱和密码可查找或创建账号。同一 RPC 还支持用户名加密码登录已有账号。 | 邮箱注册、登录、找回和游戏会话已有实现。是否支持用户名登录属于账号产品策略。[上游登录分支][auth-api] · [Astra 账号](../../../server/platform/backend/auth.go) |
| Custom | 用应用给出的自定义标识查找/创建账号。 | 自定义标识如何证明归属应由调用方约定。面向公众的登录适合使用受信提供器验证凭据。[上游自定义与设备身份][local-auth] |
| Device | 使用设备标识查找或创号，在身份表中管理多设备关联。 | Astra 游客登录凭随机密钥创建或恢复，邮箱转正保留原账号。多设备身份关联取决于客户端入口。[上游设备身份][local-auth] · [游客验证](../ACCOUNTS.md#游客登录和转正) |
| Apple | 校验 Apple 身份 token 与配置的 bundle ID，可选择导入邮箱。 | 按渠道。账户身份与 App Store 支付身份各有验证入口。[Apple 身份核验][apple-auth] |
| Game Center | 验证由玩家标识、bundle ID、时间和 salt 组成的信息及其 Apple 签名。 | 按渠道。Game Center 与 Sign in with Apple 的凭据类型及账号合并规则分别验证。[Game Center 校验][game-center] |
| Google | 支持验证 Google ID token，以及用授权码换取 Play Games 身份的路径。允许的客户端 ID 由配置提供。 | 按渠道。应分别验证 Web/移动客户端的受众及身份映射。[Google 核验与授权码处理][social] |
| Facebook | 先尝试 Limited Login token，再尝试 Graph API 身份。登录/绑定可触发好友导入，也有独立 `ImportFacebookFriends`。 | 按渠道。好友同步要与登录成功、导入权限不足和外部账号尚未绑定的情况分别验收。[上游身份选择][facebook-auth] · [好友拉取][friends] |
| Facebook Instant Game | 用应用密钥验证签名玩家数据并取出该应用的玩家标识。 | 按渠道。Instant Game 的身份、Facebook 登录和 Instant Game 付款是三个不同入口。[签名玩家数据][instant-auth] |
| Steam | 通过 Steam Partner 的 `AuthenticateUserTicket` 验证票据。登录可选首次创号。可用 `GetFriendList` 导入好友，也提供 `ImportSteamFriends`。 | 已有票据验证、绑定、登录、解绑和关联会话撤销。当前要求先绑定已有 Astra 账号。首次 Steam 自动创号与好友导入仍待产品选择及测试。[上游 Steam 认证][steam-auth] · [好友查询][friends] · [Astra 启动和 SDK 使用](../BACKEND.md#平台身份与订单验单) |
| 命名 Go 提供器 | 可登记独立身份实现，名字折叠大小写并检查重复。提供器返回外部 ID，还可返回用户名、会话变量、供拉取好友使用的元数据。新账号及外部绑定在一个事务创建，好友导入失败不推翻认证。服务端变量覆盖客户端同名变量。 | Astra 可按渠道独立注册身份验证和订单验证。`VerifyIdentity` 返回受信外部 ID，PostgreSQL 维护渠道内唯一绑定。只提供身份的渠道可绑定、登录和解绑。首次自动创号、会话变量和好友导入按渠道决定。[Astra 渠道注册](../BACKEND.md#平台身份与订单验单) · [上游注册][auth-register] · [认证事务][auth-core] · [返回身份与会话][auth-vars] |

Nakama 自带的签名校验、社交 HTTP 适配器和商店请求代码在固定提交的 `social`、`iap` 两个目录可读。邮箱与自定义标识使用本地账号处理。Astra 的假 Steam HTTP 服务与临时 PostgreSQL 测试覆盖登录票据、归属冲突、解绑撤销和重复兑换。真实外部服务端的策略及商家后台均在源码审计范围之外。[上游社会化身份实现][social] · [Astra 现有用例](../../../server/platform/backend/platforms_test.go)

## 商店验证、持久化和权益

上游玩家协议有 **6 个一次性购买验证入口、3 个订阅验证入口、2 个订阅读取入口**。购买/订阅验证默认持久化，调用者可显式只验证。Go 模块另可按事务 ID 读购买、按用户和商品读订阅、列出两种记录。运营端可查单条与分页列表。记录中的商店、交易 ID、退款时间、原始渠道结果可用于客服核对。玩家发货、追回资产仍是游戏的业务决定。[玩家付款入口][iap-api] · [运行时查询][iap-query] · [运营购买][console-purchase] · [运营订阅][console-subscription]

| 渠道 | 实际处理 | Astra 的对应关系 |
| --- | --- | --- |
| Apple App Store | 验证签名交易 JWS，也保留旧收据验证路径。按交易类型分别执行购买或订阅验证，会记录生产/沙箱信息。提供 Apple 通知接收和专用回调。 | 按渠道。需要沙箱交易及通知来验收原始交易 ID、续期、退款和账号归属。[购买验证][apple-buy] · [订阅验证][apple-sub] |
| Google Play | 使用服务账号凭据和购买 token 查询 Play API，购买与订阅分别验证。通知路径会重新查询商店以取得订阅或作废交易的实际信息。 | 按渠道。可复用“服务端向渠道核实”的边界，需要独立处理 Play 的商品、订阅和状态变化。[Play 核验][google-verify] · [通知拉取][google-notice] |
| Huawei | 验证签名购买数据，使用应用凭据查询渠道并处理一次性购买。 | 按渠道。须验证密钥、归属、状态及同一渠道订单的幂等。[Huawei 适配器][huawei] |
| Facebook Instant | 验证签名付款数据并转换为一次性购买记录。 | 按渠道。使用独立付款测试数据验证签名与交易标识。[付款验证][facebook-pay] |
| Samsung Galaxy Store | 通过 purchase ID 查收据和状态，配置及返回都提供包名时再比对包名。 | 按渠道。当前登记的是一次性购买，不能据此计入 Samsung 订阅或通知。[Samsung 查单][samsung] |
| 命名 Go IAP 提供器 | 独立于身份提供器。注册时检查唯一名称和存储代码，预留内置商店名/代码。可返回多笔购买或订阅，支持可信 Go 调用传入覆盖参数。还可登记通知端点。 | Astra 可独立注册单笔验单。验单方可证明订单对应同渠道绑定的身份或直接证明 Astra 账号归属。双宿主验证仅登记购买能力的渠道可以安全发货，缺少或冲突的订单归属会拒绝。多笔验单、只验证、订阅及渠道状态通知按发行需求扩展。[Astra 回归](../../../server/platform/backend/platform_capabilities_test.go) · [接口约定][provider-types] · [注册校验][iap-registry] · [多笔验证与去重][generic-buy] |
| Astra Steam | Nakama 该版本未提供内置 Steam IAP 验证 RPC。Astra 使用 `QueryTxn` 查询已存在的订单，发货要求状态成功、单商品且数量为 1，校验 Steam 账户、角色归属、含税金额及货币。 | 发货回执与资产共用事务，重复兑换只发一次。运营可复核已发货订单，对渠道证实的退款或拒付保留结果并追回游戏资产。付款创建和完成、玩家购买历史以及定时账单对账按发行流程跟踪。[Astra 适配器](../../../server/platform/backend/steam.go) · [订单运营](../BACKEND.md#运营渠道订单) · [C# 入口](../../../client/network/Astra.Network/BackendClient.Platform.cs) |

## 通知与对账能保证什么

- **Apple。** 处理订阅、续订、到期、续费状态变更及退款等通知。一次性购买退款分支能更新购买记录并触发可选回调。这个提交的 Apple **订阅退款**分支构造退款结果后调用订阅回调，该分支中未见通常使用的 `upsertSubscription`。对自己的服务应明确分别验收“收到通知”“权益查询已变化”“补偿入账已完成”。[订阅分支][apple-events] · [两条退款路径][apple-refund]
- **Google。** 订阅通知将部分类型映射为订阅、续订、到期和取消。作废通知再区分订阅与一次性购买，向 Play 查询后更新相应记录。普通 `OneTimeProductNotification` 分支在固定版本中显式留空。`refund_check_period_min` 已弃用，未找到由该字段驱动的退款轮询任务。[通知分支][google-notice] · [作废订单处理][google-void] · [弃用字段][deprecated]
- **自定义商店。** 应用负责验证通知原文、头部及查询参数。宿主能消费多条规范化更新，订阅按原始交易 ID 查找，单笔购买通知只处理退款。跨商店 ID 冲突、缺少归属、数据库失败及业务回调失败有不同处理。框架具备 upsert 和回调，不能由此推出重复通知下游戏奖励只执行一次或旧通知永远无法覆盖新状态。[上游通知处理][generic-notice] · [订阅状态写入][sub-store]
- **Astra Steam。** 兑换时发现退款会拒绝发货。运营可通过单笔渠道结算证据复核原始发货记录，持久登记退款或拒付，并原子追回原先发放的金币和物品。现有测试覆盖双宿主重试、冲销状态单向保留、拒付后的待处理资产和审计失败回滚。真实 Steam 测试应用及全量账单需由发行侧提供。[订单协议](../BACKEND.md#运营渠道订单) · [PostgreSQL 回归](../../../server/platform/backend/platform_refunds_postgres_test.go)

## 可执行的验收边界

1. **PC Steam 首发。** 用同一 Steam 测试应用完成受众匹配的真实票据绑定、登录、解绑、两账号争用和重复兑换。取得支付已成功、尚未成功及已退款三种测试订单。在兑换后制造退款，验账并记录处理结果。付款从何处发起和完成，以及退款时如何处理已使用的道具，需要产品明确。
2. **通用账号和订单层。** 第二个实现只提供身份验证或只提供验单，检查能力独立装配。若支持自动创号，同时发起两次首次登录，检查最终账号与绑定唯一。为已存的订单提供有权限的运维查询及复核，验收多次、乱序和跨账号提交的结果。
3. **启用订阅或新商店时。** 以实际商店沙箱串联首购、续期、取消、到期、退款、重复通知、延迟通知和暂时无法查询商店。重启后能恢复最后可信状态，同一事件的补偿只执行一次。各商店返回的交易身份、通知认证和处理期限需要独立联测。

此页已审阅可取得的身份/IAP 适配器。用户自定义提供器按契约由应用注入，具体厂商实现需由产品选择后提供或接入。Satori 是另一项外部 LiveOps 产品，本地有 HTTP 客户端。舰队管理通过插件注入具体后端。二者不计入账号和 IAP 渠道数。[Satori 客户端][satori] · [舰队扩展装配][fleet] · [上游运行时能力登记](NAKAMA_RUNTIME.md)

## 复核入口

以下脚本在 Nakama 检出目录运行。它按固定 Git 对象检查玩家协议的 43 个入口，同时确认对应的 `ApiServer` 方法在服务端源码中存在。Go 插件契约另核对锁定依赖的公开定义。第三方在线系统和商户凭据不参与本项计数。[提供器契约][provider-types]

```python
import re
import subprocess

pin = "e33f5e72c6fe82c45dc62a7a7bcee28a6647378e"
def read(path):
    return subprocess.check_output(["git", "show", pin + ":" + path], text=True, encoding="utf-8")

providers = ["", "Apple", "Custom", "Device", "Email", "Facebook", "FacebookInstantGame", "GameCenter", "Google", "Steam"]
expected = {op + p for op in ("Authenticate", "Link", "Unlink") for p in providers}
expected.update({"ImportSteamFriends", "ImportFacebookFriends", "GetSubscription", "ListSubscriptions"})
expected.update("ValidatePurchase" + p for p in ("", "Apple", "Google", "Huawei", "FacebookInstant", "Samsung"))
expected.update("ValidateSubscription" + p for p in ("", "Apple", "Google"))
def relevant(method):
    prefixes = ("Authenticate", "Link", "Unlink", "Import", "ValidatePurchase", "ValidateSubscription")
    return method.startswith(prefixes) or method in {"GetSubscription", "ListSubscriptions"}

proto = set(re.findall(r"^\s*rpc\s+(\w+)\s*\(", read("apigrpc/apigrpc.proto"), re.M))
api = set()
for name in ("authenticate", "link", "unlink", "friend", "purchase", "subscription"):
    api.update(re.findall(r"func \(s \*ApiServer\) (\w+)\(", read("server/api_" + name + ".go")))
assert len(expected) == 43 and {m for m in proto if relevant(m)} == expected
assert expected <= api
print(len(expected))
```

[player]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/apigrpc/apigrpc.proto#L125-L273
[auth-api]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_authenticate.go#L294-L397
[links]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_link.go#L122-L169
[unlink]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_unlink.go#L99-L177
[go-auth]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/vendor/github.com/heroiclabs/nakama-common/runtime/runtime.go#L1223-L1243
[steam-auth]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_authenticate.go#L788-L846
[friends]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/social/social.go#L260-L299
[auth-register]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go.go#L164-L213
[auth-core]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_authenticate.go#L124-L256
[auth-vars]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_authenticate.go#L739-L773
[social]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/social/social.go#L349-L460
[local-auth]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_authenticate.go#L259-L424
[apple-auth]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/social/social.go#L686-L830
[game-center]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/social/social.go#L612-L660
[facebook-auth]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_authenticate.go#L538-L554
[instant-auth]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/social/social.go#L301-L347
[iap-api]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/apigrpc/apigrpc.proto#L718-L786
[iap-query]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go_nakama.go#L3486-L3525
[console-purchase]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_purchase.go#L30-L102
[console-subscription]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_subscription.go#L30-L102
[apple-buy]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_purchase.go#L47-L139
[apple-sub]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_subscription.go#L301-L404
[google-verify]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/iap/iap.go#L416-L449
[google-notice]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_subscription.go#L1534-L1668
[huawei]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/iap/iap.go#L767-L853
[facebook-pay]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/iap/iap.go#L883-L920
[samsung]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/iap/iap_samsung.go#L82-L147
[provider-types]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/vendor/github.com/heroiclabs/nakama-common/runtime/runtime.go#L1134-L1222
[iap-registry]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/iap_provider_registry.go#L55-L96
[generic-buy]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_purchase.go#L650-L738
[apple-events]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_subscription.go#L1015-L1147
[apple-refund]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_subscription.go#L1266-L1409
[google-void]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_subscription.go#L1662-L1876
[deprecated]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L1450-L1457
[generic-notice]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_subscription.go#L1910-L2117
[sub-store]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_subscription.go#L859-L948
[satori]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/internal/satori/satori.go#L78-L139
[fleet]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go.go#L3708-L3739
