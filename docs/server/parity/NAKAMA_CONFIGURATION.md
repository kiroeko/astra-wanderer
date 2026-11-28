# Nakama 启动配置逐项对照

固定 Nakama 提交 `e33f5e72` 的 `server/config.go`。从根结构递归，共有 **22 个根键、140 个具名叶子路径**。其中 4 个叶子直接在根下，18 个根键是配置对象。数组按一个设置计数，同一类型在两个作用域出现时分别计数。这个数字包括弃用键和只声明但未找到运行时读取的键。它衡量已核查的配置表面，无法代表功能完成率。[根结构与默认构造][config] · [Astra 启动配置](../CONFIGURATION.md)

## 启动、读取与运行中修改

- Nakama 先扫描命令行找出 YAML 文件列表，按顺序读入同一个默认配置，再用显式命令行参数覆盖。`runtime.env` 单独按变量名合并，结果排序。程序在启动时校验并生成告警。`migrate` 使用数据库配置和专用 `limit`，`limit` 标为 `json:"-"`，不计入下表。`check` 专门加载模块路径检查运行时模块。[解析顺序][parse] · [校验][validate] · [命令分派][commands]
- Nakama 运营 API 的 `GET /v2/console/config` 克隆启动配置，逐项遮蔽指定值，并返回 JSON 字符串、启动告警和服务端版本。这个接口只读。该提交的 `Clone` 没有复制 `config` 文件列表和 `party` 子树，因此控制台响应也无法还原整份启动输入。可信 Go 初始化器的 `GetConfig` 取得另一份通过窄接口访问的克隆，入口共 10 个 getter，涵盖节点、关停宽限和 8 组设置。两处的可见字段及调用权限不同。[运营读接口][get-config] · [克隆字段][clone] · [运行时配置投影][projection] · [Go 扩展入口][go-init]
- Astra 只选择一个 v1 JSON 文件，使用默认值、文件及显式参数的覆盖顺序。`check-config` 输出选定的有效字段，运维页面通过 `/v1/admin/runtime-settings` 查看或更新白名单运行参数。按时间和玩家分组发布的玩法配置有独立记录。三者分别服务于宿主启动、集群运维和玩法内容。本次没有读取本机私有配置或凭据。[启动加载](../../../server/cmd/astra/config_windows.go) · [本地摘要](../../../server/cmd/astra/check_config_windows.go) · [运行参数](../../../server/platform/backend/runtime_settings.go) · [配置发布](../../../server/platform/backend/config_releases.go)

## 140 个叶子路径

第一列是 Nakama 根键，第二列列出该组的全部路径后缀。`根` 表示直接使用第二列的字段名。第三列区分 Astra 已有的可配项、固定实现、其他实现路径以及需要验证的能力。引用来自上游实际配置或调用位置。

| 根键 | 叶子字段 | 与 Astra 的对应关系 |
| --- | --- | --- |
| `根` | `name`、`config`、`shutdown_grace_sec`、`data_dir` | Astra 通过 `host.node`、`-config`/`ASTRA_CONFIG`、`host.drain` 设置节点、文件和排空时间。回放、持久事件日志及地图分别指定路径。Nakama 的数据目录还给默认模块目录提供基路径。[Nakama 启动][config] · [Astra 宿主配置](../CONFIGURATION.md) |
| `logger` | `level`、`stdout`、`file`、`rotation`、`max_size`、`max_age`、`max_backups`、`local_time`、`compress`、`format` | Nakama 可选级别、输出目标、编码和本地文件滚动。Astra 启动入口把结构化 JSON 写到标准错误。采集、切分及保留可由部署环境承担，宿主 JSON 尚无级别或输出选项。[上游日志装配][logging] · [Astra 日志初始化](../../../server/cmd/astra/main_windows.go) |
| `metrics` | `reporting_freq_sec`、`namespace`、`prometheus_port`、`prefix`、`custom_prefix`、`custom_scope_limit` | Astra 在现有 HTTP 监听器以运营权限提供 `GET /metrics`，由采集器设置抓取周期。指标前缀为 `astra_`。独立监听、命名空间以及有作用域上限的自定义扩展指标需另验。Nakama 的内部报告周期与 Prometheus 抓取周期也可各自取值。[上游统计][metrics] · [Astra 导出](../../../server/platform/backend/http_admin.go) |
| `session` | `encryption_key`、`refresh_encryption_key`、`token_expiry_sec`、`refresh_token_expiry_sec` | Nakama 使用签名密钥和两类时限。Astra 签发随机不透明令牌，PostgreSQL 只存散列，刷新时轮换，撤销时在库中失效。访问和刷新时限分别固定为 30 分钟与 30 天，尚无启动项。[上游会话结构][sessions] · [Astra 签发和刷新](../../../server/platform/backend/auth.go) |
| `session` | `single_socket`、`single_session`、`single_match`、`single_party` | 上游在认证、实时接入和加入时处理旧会话或旧成员关系，启用后两项要求单 socket。Astra 的游戏会话、GNS 席位和持久队伍分别有所有权校验。整账号的并发登录、踢旧连接和自动离开旧玩法策略仍需单独设计与双客户端测试。[上游校验][validate] · [单场比赛策略][single-match] · [Astra 席位](../../../server/platform/netcode/room_control.go) |
| `socket` | `port`、`address`、`protocol`、`server_key`、`ssl_certificate`、`ssl_private_key` | Astra 用 `host.http`/`host.udp` 及公告地址配置 HTTP 和 GNS，用 `host.tls_cert`/`host.tls_key` 配置 HTTP TLS。游戏数据经 GNS 身份和席位授权，HTTP 经账号会话。上游 `server_key` 属于特定 API 调用凭证，`protocol` 选择 TCP 地址族。[上游 socket 结构][socket] · [上游凭证读取][api-auth] · [Astra 传输配置](../CONFIGURATION.md) |
| `socket` | `max_message_size_bytes`、`max_request_size_bytes`、`read_buffer_size_bytes`、`write_buffer_size_bytes`、`read_timeout_ms`、`write_timeout_ms`、`idle_timeout_ms` | Astra 有每连接消息与字节配额、协议载荷上限，常用 JSON 解码器固定 32 KiB。HTTP 读取、写入、空闲超时固定在宿主。WebSocket 预分配缓冲属于不同传输。可调 HTTP 限额与超时需验证普通请求及 SSE 长连接。[上游 WebSocket 入口][ws-open] · [Astra JSON 入口](../../../server/platform/backend/http.go) · [HTTP 宿主](../../../server/cmd/astra/main_windows.go) |
| `socket` | `write_wait_ms`、`pong_wait_ms`、`ping_period_ms`、`ping_backoff_threshold`、`close_ack_wait_ms`、`outgoing_queue_size` | 上游控制 WebSocket 的写入、ping/pong、活跃时跳过 ping、关闭应答和慢连接队列。Astra 有 GNS、应用心跳、客户端静默超时和房间 `reliable_queue_size`。这些覆盖不同层，WebSocket 时间参数无法直接复制到 UDP。用丢包、延迟、断线和可靠队列满验证宿主行为。[上游会话循环][websocket] · [Astra 配置与客户端时钟](../CONFIGURATION.md) · [弱网验收](../../network/QUALITY.md) |
| `socket` | `response_headers`、`proxy_count` | Nakama 载入配置时解析附加响应头，按代理跳数选择客户端地址。Astra API 设置固定缓存、安全和 CORS 响应头，支持 `host.admin_origin`。部署需要可信转发链时，应验证来自直连与受信代理请求的地址归属。[上游头解析][validate] · [代理地址选择][proxy] · [Astra HTTP](../../../server/platform/backend/http.go) |
| `database` | `address`、`conn_max_lifetime_ms`、`max_open_conns`、`max_idle_conns`、`dns_scan_interval_sec` | 上游校验地址列表，当前 `DbConnect` 使用第一个地址，设定连接池并周期检查 DNS 变化。Astra 配置 PostgreSQL 单端点或 DSN。连接池固定最多打开 24、空闲 8，空闲期限 5 分钟、寿命 30 分钟。按环境调池和故障切主后的恢复时间仍需实测。[上游数据库实际连接][database] · [Astra PostgreSQL 连接池](../../../server/platform/backend/store.go) |
| `social` | `steam.publisher_key`、`steam.app_id`、`facebook_instant_game.app_secret`、`facebook_limited_login.app_id`、`apple.bundle_id` | Steam 身份验证可对应 `steam.app_id` 和 `steam.web_key` 或其环境变量配置。上游另用 Steam 凭据导入好友，Astra 仍需针对所选渠道独立验收好友授权与导入。Facebook 两种令牌及 Apple 身份按发行渠道接入。[上游渠道字段][social] · [Steam 认证与导入][steam] · [Astra 渠道](../BACKEND.md) |
| `runtime` | `env`、`path`、`http_key`、`js_entrypoint` | 上游支持模块环境、发现目录、RPC 服务凭证和 JavaScript 入口。Astra 以 Go 编译期依赖装配玩法，秘钥按组件解析。命名 RPC 的服务端身份与授权为独立平台能力。Lua/JS 脚本发现属于引入相应运行时才需要的设置。[上游运行时][runtime] · [Astra 模块边界](../SCHEDULING.md) · [扩展入口登记](NAKAMA_RUNTIME.md) |
| `runtime` | `lua_min_count`、`lua_max_count`、`js_min_count`、`js_max_count`、`lua_call_stack_size`、`lua_registry_size`、`lua_read_only_globals`、`js_read_only_globals`、`lua_api_stacktrace`、`min_count`、`max_count`、`call_stack_size`、`registry_size`、`read_only_globals` | 前九项控制特定 VM 的池、Lua 栈与注册表、可写全局和错误栈。末五项是影响 Lua getter 的旧键，上游解析和校验仍识别。Astra 使用 Go 扩展，维持单一 v1 配置即可。应用回调的资源隔离仍可独立验证。[上游 getter 与默认值][runtime] · [脚本绑定核对](NAKAMA_SCRIPTING.md) |
| `runtime` | `event_queue_size`、`event_queue_workers` | 上游启动固定数量 worker 共用有界事件队列，队列满会计数并丢弃。Astra 的可信 Go 注册可指定容量和回调期限，单 worker 保序，繁忙时可见 `429 events_busy`。目前事件容量属于 Go 装配选项，启动 JSON 未开放。多 worker 会改变跨事件交付顺序，压测应记录每个处理器看到的结果。[上游队列][events] · [Astra 事件](../PLATFORM_EVENTS.md) |
| `match` | `input_queue_size`、`call_queue_size`、`signal_queue_size`、`join_attempt_queue_size`、`deferred_queue_size` | 上游分配五种用途的缓冲。Astra 可通过 `room_defaults` 或 `modes` 设置房间邮箱、每连接邮箱、逐步输入、可靠输出及每 tick 事件容量。准入、宿主信号和延期广播存在不同的执行路径。每种负载是否需要独立预算，须在正常移动与一类队列过载并存时验证。[上游房间通道][match] · [Astra 房间参数](../../../server/game/catalog/settings_windows.go) · [宿主信号](../../../server/platform/backend/room_signal.go) |
| `match` | `join_marker_deadline_ms`、`max_empty_sec`、`label_update_interval_ms` | 上游分别控制加入标记有效期、空场存活上限、目录标签批处理。Astra 有 `network.join_timeout`、席位票据和超时回收。普通房与匹配房使用不同的固定空闲期限。标签可更新并写入跨宿主目录，暂未公开相同的三个计时旋钮。[上游加入标记][join] · [上游标签批处理][labels] · [Astra 回收](../../../server/platform/backend/rooms.go) · [标签更新](../../../server/platform/backend/room_listing.go) |
| `tracker` | `event_queue_size` | 上游把同一个容量值分别用于 presence tracker 与状态队列。Astra 的 presence 和 SSE 借助数据库版本、有限订阅及唤醒合并，唤醒次数与状态变化次数可不同。大规模上下线、订阅上限、断线补读与可观测性应按该模型测量。[上游 tracker][tracker] · [状态注册表][status] · [Astra 事件流](../../../server/platform/backend/live.go) |
| `console` | `address`、`port`、`max_message_size_bytes`、`read_timeout_ms`、`write_timeout_ms`、`idle_timeout_ms` | 上游为运营监听单独配置地址、大小与超时。Astra 的 React 可独立部署，运营 HTTP API 与玩家 HTTP 共用监听和宿主固定超时，由运营作用域与权限保护。若需独立监听、资源预算或部署网段，仍需端到端验证。[上游运营设置][console] · [Astra 运营入口](../../../server/platform/backend/http_admin.go) |
| `console` | `username`、`password`、`signing_key`、`token_expiry_sec`、`disable_display_name_search` | 上游有内置运营账号、令牌签名/有效期、显示名搜索开关。Astra 显式初始化 PostgreSQL 运营账号，运营作用域使用存储在库中的会话。已有账号权限控制，独立运营 TTL 和搜索开关不在启动 JSON 中。[上游运营设置][console] · [上游搜索分支][console-search] · [Astra 认证与运营](../BACKEND.md) |
| `console` | `mfa.storage_encryption_key`、`mfa.admin_account_enabled` | 上游另在 `console.mfa` 建立同类型对象，克隆时也会复制。固定版本运营认证与 MFA 持久化读取根 `GetMFA()`，见下方 `mfa`。两个输入路径都计数，行为验收只算实际生效的一处。[上游嵌套对象][console] · [顶层 getter][mfa-get] · [运营认证实际读取][console-mfa] |
| `leaderboard` | `blacklist_rank_cache`、`rank_cache_workers`、`callback_queue_size`、`callback_queue_workers` | 上游前两项选择禁用缓存的榜和缓存构建并发，后两项限制赛程回调积压和并发。Astra 榜单、窗口及成绩查询使用 PostgreSQL，开放与回填缓存、重置/赛事结束通用回调和相应积压预算需单独验收。[上游名次缓存][ranks] · [上游回调调度][scheduler] · [Astra 榜单](../LEADERBOARDS.md) |
| `matchmaker` | `max_tickets`、`interval_sec`、`max_intervals`、`rev_precision`、`rev_threshold` | 上游按会话或队伍限制票据，按 interval 搜索，等待轮数影响人数放宽，反向验证也可设阈值。Astra 限制活跃票、支持双向数值约束、有固定凑满等待和搜索预算。`matchmaking.queue_limit` 和 `matchmaking.ticket_seconds` 是运行参数，分别限制全局排队组数和新票寿命。它们不能推出上游五种调节行为都已实现。[上游造票及周期][matching] · [反向检查][reverse] · [Astra 搜索](../../../server/platform/backend/matchmaker.go) · [运行参数](../../../server/platform/backend/runtime_settings.go) |
| `iap` | `apple.shared_password`、`apple.notifications_endpoint_id`、`google.client_email`、`google.private_key`、`google.notifications_endpoint_id`、`huawei.public_key`、`huawei.client_id`、`huawei.client_secret`、`facebook_instant.app_secret`、`samsung.package_name` | 属于五个渠道的验单或通知设置。Astra 已接入可配置 Steam 的身份与验单，其他商店各自需要凭据、签名、归属、权益幂等和实际通知验收。回调端点标识只属于需要通知的渠道。[上游验单入口][purchase] · [商店通知注册][notifications] · [Astra 平台适配器](../../../server/platform/backend/platforms.go) |
| `iap` | `google.refund_check_period_min`、`google.package_name` | 这两个 Google 配置字段标为弃用。固定源码的 Google 通知路径使用通知中的包名。若产品启用退款或订阅，需验收相应交易变化和交付结果，不能把旧字段当作轮询已运行的证据。[上游定义][google-iap] · [通知消费][google-notice] |
| `google_auth` | `credentials_json`、`client_ids` | 上游解析 OAuth 凭据，将许可的客户端 ID 传入身份客户端。Astra 启动装配支持 Steam。Google 身份提供方按发行范围验收 token 受众和绑定等行为。[上游解析][parse] · [身份客户端装配][google-auth] · [Astra 服务装配](../../../server/cmd/astra/services_windows.go) |
| `satori` | `url`、`api_key_name`、`api_key`、`signing_key`、`server_key`、`cache_enabled`、`cache_disabled`、`cache_mode`、`cache_ttl_sec`、`http_timeout_ms`、`retry_count` | 属于外部 Satori 服务。上游校验连接与缓存策略，运行时使用 `cache_disabled`，`cache_enabled` 是弃用字段。Astra 自有配置发布覆盖部分玩法需求。如选外部供应器，另验鉴权、超时、重试、缓存与用户隔离。[上游配置与校验][satori] · [实际装配][satori-use] · [Astra 配置发布](../../../server/platform/backend/config_releases.go) |
| `storage` | `disable_index_only` | 上游可覆盖定义为 index-only 的索引，强制读数据库。Astra 从配置声明 PostgreSQL 索引字段，查询从存储对象与持久索引投影取结果。如果引入纯索引返回，要补权限、过期数据和切换一致性验证。[上游查询选择][storage] · [Astra 查询](../../../server/platform/backend/storage_index.go) |
| `mfa` | `storage_encryption_key`、`admin_account_enabled` | 上游顶层配置控制运营 MFA 加密及内置管理员强制绑定。Astra 以 `host.operator_mfa_key_env` 装载加密密钥，另外支持对运营账号要求绑定、重置与恢复。全局启动强制策略和逐账号策略应分别验证。[上游认证][console-mfa] · [Astra MFA 实现](../../../server/platform/backend/operator_mfa.go) · [Astra 管理入口](../../../server/platform/backend/operator_mfa_management.go) |
| `party` | `label_update_interval_ms`、`idle_check_interval_ms` | 上游按两种周期处理公开标签并检查队伍空闲。Astra 在队伍事务里提交目录设置，队伍可在 PostgreSQL 持久存在。在线席位、过期申请、临时队伍数据各有生命周期。若引入自动解散空闲队伍，需明确离线保留与重组规则。[上游队伍循环][party] · [Astra 目录](../../../server/platform/backend/party_listings.go) · [队伍生命周期](../PARTIES.md) |

## 仍需验收的通用能力

1. **启动配置的运营视图。** 已有按节点查阅的白名单报告和独立权限，包含配置格式版本，启动报告与集群运行参数分设入口。Nakama 配置告警清单仍需与 Astra 的严格启动校验比较。[Astra 宿主配置](../HOST_CONFIGURATION.md)
2. **会话与入口容量。** 用同一账号两台客户端验证登录、旧会话、GNS 连接、席位及队伍的所有权变化。对 HTTP 正常请求、慢连接和持久 SSE 分别验证期限。验证代理部署时能获得约定的真实来源。再决定需要放到启动 JSON 的参数。
3. **数据库与宿主预算。** 用并发玩家及后台写入观察池等待和恢复时间，切换测试数据库服务地址，记录现有连接与新连接的结果。对输入、入房、信号、非关键事件和存在通知分别制造积压，验证同宿主其他房间能前进，慢读方可恢复，指标能解释拒绝原因。
4. **匹配与后台调度。** 分别测热门和稀有条件的等待分位数、队列上限、公平性和放宽条件。对榜单回调、运营采集和房间/队伍清理的调度周期做负载验收。明确哪些预算应在宿主 JSON 配置，哪些由集群运行参数控制。脚本 VM、特定商店、Satori 的设置由是否接入实际运行时或供应器决定。

## 复核计数与表格覆盖

在 Astra 根目录运行下面的 Python，传入本地 Nakama 路径。脚本从固定 Git 对象读取结构体，验证 YAML 和 JSON 对外键名一致，递归展开、检查叶子数量，并逐项比对本页清单。它不会读取配置值。派生字段包括解析后的响应头、证书、OAuth 对象和运行时环境映射，均不属于有名字的输入叶子。

```python
from collections import Counter
from pathlib import Path
import re
import subprocess
import sys

pin = "e33f5e72c6fe82c45dc62a7a7bcee28a6647378e"
source = subprocess.check_output(
    ["git", "-C", sys.argv[1], "show", pin + ":server/config.go"], text=True, encoding="utf-8"
)
types = {}
for name, body in re.findall(r"^type (\w+) struct \{\n(.*?)^\}", source, re.M | re.S):
    fields = []
    for field_type, yaml, json in re.findall(r'^\s*\w+\s+(\S+)\s+`yaml:"([^"]+)" json:"([^"]+)"', body, re.M):
        assert yaml == json
        if yaml != "-":
            fields.append((yaml, field_type.lstrip("*")))
    types[name] = fields

def leaves(type_name, prefix=""):
    for name, kind in types[type_name]:
        path = prefix + name
        if kind in types:
            yield from leaves(kind, path + ".")
        else:
            yield path

expected = list(leaves("config"))
page = Path("docs/server/parity/NAKAMA_CONFIGURATION.md").read_text(encoding="utf-8")
listed = []
for group, cell in re.findall(r"^\| `([^`]+)` \| ([^|]+) \|", page, re.M):
    for name in re.findall(r"`([^`]+)`", cell):
        listed.append(("" if group == "根" else group + ".") + name)
assert len(types["config"]) == 22 and len(expected) == 140
assert Counter(listed) == Counter(expected)
print(len(types["config"]), len(expected), len(listed))
```

[config]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L475-L534
[parse]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L67-L143
[validate]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L146-L438
[commands]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/main.go#L85-L143
[get-config]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_config.go#L32-L110
[clone]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L534-L565
[projection]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L651-L679
[go-init]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go.go#L96-L105
[logging]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/logger.go#L37-L130
[metrics]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/metrics.go#L128-L203
[sessions]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L764-L826
[single-match]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/pipeline_match.go#L205-L218
[socket]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L828-L862
[api-auth]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api.go#L395-L425
[ws-open]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/socket_ws.go#L26-L52
[websocket]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/session_ws.go#L109-L145
[proxy]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api.go#L697-L782
[database]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/db.go#L40-L198
[social]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L968-L1081
[steam]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_authenticate.go#L810-L845
[runtime]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L1088-L1199
[events]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_event.go#L24-L72
[match]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/match_handler.go#L119-L169
[join]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/match_presence.go#L62-L81
[labels]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/match_registry.go#L177-L198
[tracker]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/tracker.go#L193-L215
[status]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/status_registry.go#L70-L88
[console]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L1255-L1297
[console-search]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_account.go#L452-L476
[mfa-get]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L644-L649
[console-mfa]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_authenticate.go#L126-L193
[ranks]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/leaderboard_rank_cache.go#L119-L164
[scheduler]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/leaderboard_scheduler.go#L68-L118
[matching]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/matchmaker.go#L686-L704
[reverse]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/matchmaker_process.go#L123-L159
[purchase]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_purchase.go#L48-L300
[notifications]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console.go#L224-L243
[google-iap]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L1450-L1456
[google-notice]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/core_subscription.go#L1653-L1670
[google-auth]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/main.go#L175-L181
[satori]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/config.go#L1472-L1551
[satori-use]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime.go#L729-L751
[storage]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/storage_index.go#L607-L634
[party]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/party_registry.go#L126-L161
