# 服务端启动配置

在 `server` 目录把示例复制为 `configs/config.local.json`。在这份 JSON 填写 PostgreSQL 连接、需要的服务密钥和初始管理员。Git 忽略 `configs/*.local.json`。首次运行或开发期调整结构后，把配置指向空库。`serve` 或 `provision-admin` 首次连接时会直接安装当前 v1 表结构。[配置示例](../../server/configs/config.example.json) · [持久化数据协议](DATA.md)

```powershell
if (!(Test-Path ./configs/config.local.json)) {
    Copy-Item ./configs/config.example.json ./configs/config.local.json
}
# 填好本机文件后执行
go run ./cmd/astra check-config
go run ./cmd/astra provision-admin
go run ./cmd/astra serve
```

`check-config` 使用与 `serve` 相同的配置和覆盖顺序。它在本地检查规则与设置，列出命中的配置文件、有效的 PostgreSQL 地址和库名、启用的玩法、频率、模板名及演练奖励。也可以传 `-config ./configs/staging.json` 查看其他部署的设置。连接可用性、监听地址能否绑定以及数据库授权在真正启动时检查。

宿主启动后，具有 `hosts.config` 权限的运营人员可以在运营台对照节点的实际生效值。[查看宿主生效配置](HOST_CONFIGURATION.md)

`serve`、`check-config`、`provision-admin` 和 `init-db` 共用 JSON 配置。使用 `-config` 选择文件，省略时依次检查工作目录的 `configs/config.local.json`、可执行文件旁的同名相对路径，以及工作目录的 `server/configs/config.local.json`。只读取首个命中的文件，显式选中的文件必须存在。没有发现本机文件时使用内置默认值。示例文件用于复制。

各字段先取内置默认值，再读取选中的 JSON，最后应用显式命令行参数，包括 `-cluster=false`。例如 `go run ./cmd/astra serve -config ./configs/staging.json -node test-2` 只读取 staging 文件，节点名取命令行的值。配置只在进程启动时读取。修改部署中的文件后排空并重启相应宿主。每个集群节点都读取自己的文件。

文件必须包含 `"format_version": 1`。其余字段按需填写。解析器校验未知字段、重复键、空值、数据类型、完整 JSON 和房间配置范围。配置文件里的相对路径从配置文件所在目录解析。命令行里的路径从当前工作目录解析。

## PostgreSQL 连接

`database.host` 接受主机名或 IP，默认 `127.0.0.1`。`database.port` 默认 5432。`database.name`、`database.user`、`database.password` 分别指定数据库、登录账号和密码。

`database.ssl_mode` 可设 `disable`、`require`、`verify-ca` 或 `verify-full`。省略时，`localhost` 与 IP 回环地址使用 `disable`，其他地址使用校验服务端证书和主机名的 `verify-full`。

也可设置 `database.dsn`，填写有明确数据库名的 PostgreSQL URL 或连接参数串。需要 `sslrootcert` 等选项时可用这种形式。`dsn` 和独立连接字段二选一，两种形式都可配置 `pool`。首次建表需要在 `public` 里创建表和函数的权限。如果宿主使用权限更窄的数据库账号，可以先用建表账号运行 `astra init-db -config ./configs/bootstrap.json`，再用运行配置开服。

### PostgreSQL 连接池预算

`database.pool` 为单个宿主进程设置 PostgreSQL 应用连接预算。每个字段都可独立省略，修改后重启对应节点。

| 字段 | 默认值 | 含义 |
| --- | --- | --- |
| `max_open_connections` | `24` | 同时打开的连接总数，包含在用和空闲连接。宿主最少需要 6 条以容纳并行匹配锁、共享锁和查询。 |
| `max_idle_connections` | `8` | 保留的空闲连接数，`0` 表示用完即关闭。显式设置时须在 0 和打开连接上限之间。省略时取 8 和打开连接上限的较小值。 |
| `max_idle_time` | `"5m"` | 空闲连接回收期限。使用 Go 时长字符串，例如 `"45s"`。`"0s"` 取消这个时限。 |
| `max_lifetime` | `"30m"` | 单条连接的最长复用时限。`"0s"` 取消这个时限。 |

为共用数据库的所有节点合计打开连接上限，并给运维和其他数据库客户端留出余量。启用 Redis 实时通知的节点可能另外各占一条用于 PostgreSQL `LISTEN` 的专用连接。`check-config` 在 `database.pool` 列出启动值，运行中的宿主可查有效上限和 Prometheus 的连接等待计数。[宿主报告](HOST_CONFIGURATION.md) · [运行指标](BACKEND.md#运行指标)

## 初始管理员

在 `administrators` 数组中为每个管理员填 `username`、`display_name`、`password`，需要邮箱时另填 `email`。用户名由 3 至 32 位英文字母、数字、点、下划线和连字符组成，登录时忽略大小写。每个用户名唯一，已填的邮箱也须唯一。初始密码至少 12 字节。

```json
{
  "administrators": [
    { "username": "ops-admin", "display_name": "运营管理员", "password": "" }
  ]
}
```

将 `administrators` 加到现有本机配置的顶层，并填好密码后执行初始化命令。

`provision-admin` 把名单一次写入 PostgreSQL，库中存储加盐密码哈希。同一名单和密码可安全重跑，任何账号冲突会撤回本批操作。`serve` 读取已建立的账号，`check-config` 只报告常规启动信息。[运营人员登录与邀请](../admin/README.md)

## 玩家账号功能开放

顶层 `accounts.public_registration` 和 `accounts.self_service_deletion` 分别控制公开注册和网页玩家中心的自助注销接口。两项默认都是 `false`，首轮试玩使用默认值。开放后，在所有公开接入节点配置同一组值。已接受的注销申请由后台按期限处理。[账号与注销流程](ACCOUNTS.md)

## Redis 跨宿主通知

在启动 JSON 的 `redis` 对象里填 `url`。本地实例可以填 `redis://127.0.0.1:6379/0`，远程 TLS 实例使用 `rediss://`。URL 支持账号、密码和结尾的库编号，凭据中的保留字符需百分号编码。`check-config` 用 `redis_configured` 表示已配置，并在本地校验格式。

`redis.channel` 默认 `astra:live:v1`。共用同一个 PostgreSQL 业务库的宿主使用同一 Redis 服务和频道。共用 Redis 的不同部署应指定各自的频道，Redis 的库编号不隔离 Pub/Sub。若使用 Redis ACL，运行账号需要在指定频道上发布和订阅，以及执行订阅健康检查。生产部署的 PostgreSQL 地址需要支持会话级的 `LISTEN` 与 advisory lock。经连接池代理访问时选择直连或会话池。

URL 未配置或 Redis 不可用时，宿主每 750 毫秒按需从 PostgreSQL 检查实时投影。Redis 正常时，已提交的主题变化会唤醒关注该主题的宿主，仍每 3 秒核对全部在用的实时投影，补读可能错过的通知。定时发布和在线过期每 750 毫秒独立检查。指标 `astra_live_redis_connected`、`astra_live_polls_total{source="redis"}` 和 `astra_live_polls_total{source="reconcile"}` 分别显示订阅状态、定向刷新和全量核对次数。[迁移验收](POSTGRESQL_MIGRATION.md)

公开房间目录按玩法推进 PostgreSQL 修订。Redis 转发对应的提示，筛选某个玩法的大厅只需要刷新自己的目录。未指定玩法的大厅会跟踪所有公开玩法，私人世界的占用更新只影响该房间自身。[公开目录接口](BACKEND.md#账号角色和入房)

集群可将 `redis.public_room_directory` 设为 `true`，用相同的 Redis URL 开启公开目录页缓存。默认关闭。`check-config` 的 `public_room_directory` 显示 `memory`、`postgresql` 或 `redis`。缓存占用独立连接池，按过滤条件和 PostgreSQL 修订共享首屏，每页最多 256 KiB，最长保留两秒并随宿主租约提前到期。Redis 账号需要对 `astra:public-rooms:v1:*` 执行 `GET` 和 `SET`。Redis 读写超时后宿主短暂退避，并继续查 PostgreSQL。[目录压力测试](LOAD_PROFILE.md#房间目录规模验收)

## Prometheus 抓取令牌

可在本机生效的启动 JSON 中设置 `metrics.scrape_token`，由 Prometheus 作为 `Authorization: Bearer …` 访问该进程的 `GET /metrics`。留空时继续使用具有 `metrics.read` 的运营会话。令牌长度为 32 至 256 个无空格的可打印 ASCII 字符。账号密码所在的本机配置同样可保存此令牌。`check-config` 和运营配置检查只显示是否已设置。[指标语义](BACKEND.md#运行指标)

## 宿主和传输

`host` 接受 `http`、`udp`、`public_api`、`public_udp`、`trusted_proxy_cidrs`、`admin_origin`、`node`、`role`、`cluster`、`direct_ip`、`udp_ca`、`exploration_config`、`dll`、`tls_cert`、`tls_key`、`drain`。端口可设为 0 以选择临时端口。`dll` 可指定 Windows 的 `astra_native.dll` 或 Linux 的 `libastra_native.so`，省略时优先读取程序同目录的库。公开监听沿用正式服务的 TLS、公告地址和 GNS 身份校验。

启用 `host.cluster` 的各宿主在 JSON 中设置同一个 32 至 256 字节的 `host.cluster_key`。单节点关闭集群时可以省略该项。

| `host.role` | 节点职责 |
| --- | --- |
| `combined` | 默认。处理匹配、运行房间并接受 UDP。单机和集群都可用。 |
| `matchmaker` | 需要集群。运行匹配调度，通过 HTTP 将房间操作路由到对应宿主。部署只需 Go 程序及共享服务的配置。 |
| `room` | 需要集群。运行房间并接受 UDP。HTTP 可接收匹配申请和玩家确认，由调度节点处理后续分配。 |

拆分部署时至少启动一个匹配节点和一个房间节点，并为每个节点分配独立的 `host.node`。集群节点共享 PostgreSQL，首个连接空库的宿主安装当前 v1，其他节点等待这笔事务完成。匹配节点与相关房间节点部署一致的玩法目录和规则。可用 `-role` 覆盖角色并用 `check-config` 核对。[调度、迟答与故障恢复](MATCHMAKING.md#集群调度)

### 两台机器都运行房间

| 部署 | 机器 A | 机器 B |
| --- | --- | --- |
| 两个进程 | 一个 `combined` 节点 | 一个 `room` 节点 |
| 独立匹配进程 | 一个 `matchmaker` 节点和一个 `room` 节点 | 一个 `room` 节点 |

所有节点启用 `host.cluster`，使用同一个 `host.cluster_key` 和同一 PostgreSQL 数据库。每个进程有独立的 `host.node`，同机进程使用不同的 HTTP 监听地址。每台房间宿主公布实际可达的 `host.public_api` 和 `host.public_udp`，并部署与该玩法族匹配的发布产物。跨机器的 `host.public_api` 使用 HTTPS，明文 HTTP 地址仅用于本地回环。先对各节点配置运行 `check-config`，再检查匹配入口和两个宿主的玩法指纹及监听地址。

建房或匹配选定宿主后，房间内的所有玩家使用该宿主发放的席位和 UDP 地址。新机器加入后可以接收新房间。已经运行的房间继续由原宿主推进，故障恢复先依据租约和代次确认旧权威失效，再发布新权威。账号、会话、订单和资产事务都以共享 PostgreSQL 为准，Redis 提供跨节点唤醒与可选目录缓存。当前三种节点角色均可提供 HTTP 入口，生产入口可把账号和支付请求集中路由到指定入口。[部署和事务边界](ARCHITECTURE.md#运行与扩展)

房间宿主也可以按玩法分工。用 `gameplay.enabled_modes` 配置各自承载的玩法，匹配节点启用需要分配的玩法。同一玩法族的指纹必须相符，有传送关系的地图一起启用。例如一组宿主承载探索，另一组承载农场，匹配入口根据玩法和指纹选址。

### 实时版本与选址

启动校验后的地图、成长规则和房间定义由玩法目录持有。匹配、房间启动、回放和发布指纹使用同一批声明。诊断与装配取得独立的可修改副本，修改启动配置后需重启对应节点才能使用新的声明。编译后的地图在房间内直接读取。[玩法目录](../../server/game/catalog/catalog.go)

`host.release` 是可选的部署发布键，最多 96 个 ASCII 键字符。同一发布的匹配程序及 Windows/Linux 房间宿主使用同一个键。仅改变 Go 或 C++ 行为、保持配置与协议 v1 不变时，也要换发布键。可用构建产物的发布编号填充该字段。

`check-config` 的 `realtime` 输出包含协议版本、发布键和每个顶层玩法族的指纹。指纹包含规则标识、动作载荷、状态契约、房间信号、启动玩法配置、角色模板和父子地图。关联子地图的变化会改变整个玩法族的指纹，其他模式可以独立部署。匹配选址仅选择同玩法同指纹的宿主。可信远程建房与发席时，目标宿主再次校验指纹，覆盖选址后目标进程替换的窗口。演练接管也要求宿主指纹与已存检查点一致。具有宿主指标权限的运营人员可在「宿主资源」或 `GET /v1/admin/host/placement` 比较各节点公布的指纹。[检查点接管](REPLAY.md#postgresql-权威转移)

### 联机发布产物校验

正式联机发布可在 `host` 中配置 `release_artifacts`。用 `Get-FileHash -Algorithm SHA256` 计算将要实际部署的 `astra.exe`、房间宿主的 `astra_native.dll` 和各客户端包内 `astra-release.json` 的摘要，填入 64 个字符的小写十六进制摘要。`host.release` 使用导出客户端时的发布键。同一发布的各节点填相同的客户端清单集合，每台节点填其平台对应的服务端和原生库摘要。纯匹配节点只校验服务端程序。

```json
{
  "release": "v1-preview",
  "release_artifacts": {
    "server_sha256": "<已部署 Go 可执行文件的 SHA-256>",
    "native_sha256": "<已部署原生模拟库的 SHA-256>",
    "client_manifests": ["<客户端 astra-release.json 的 SHA-256>"]
  }
}
```

使用已经打包的 `astra.exe check-config` 预检。`serve` 会在监听前校验同一批产物。游戏客户端校验本地安装包后报送清单摘要。服务端在账号密码登录和需要游戏会话的 API 校验摘要，包括发席和远程发席。摘要不匹配时返回 `409 client_release_mismatch`。运营凭 `hosts.config` 可以在「宿主启动配置」或 `GET /v1/admin/host/config?node=节点ID` 核对各节点验证过的摘要。发布校验用于发现错包和保证部署一致，连接安全沿用账号令牌、票据和签名 GNS。

切换发布时先排空旧宿主，再切换登录入口与房间流量。匹配和接管按玩法指纹分隔。单包预检可用 `python -B -u server/scripts/test_postgresql.py --release-client <已解压的客户端目录> -- ./game/catalog -run '^TestRealtimeFingerprint'`。[独立客户端导出](../client/README.md#独立联机发布包)

先验证新版匹配节点和房间宿主的指纹一致，再启动可用的新宿主并切换匹配入口。排空旧宿主期间保留原房间和有效旧席位。[宿主排空](BACKEND.md#集群租约与故障恢复)

`host.placement` 配置本节点接收新房时的区域和负载条件。`region` 是至多 24 字符的键，例如 `cn-east`。`max_cpu_percent`、`max_memory_percent` 按宿主机资源占用百分比判断，0 或省略关闭对应限制。到达阈值后跳过该宿主，低于阈值后随租约续期恢复，缺失采样不触发限制。已建房间和它们的出入房照常运行。自动匹配优先选票据 `region` 相同的合格宿主，也可用其他合格宿主。手动建房按房间和连接使用比例选址。[集群选址与运营入口](HOST_RESOURCES.md#新建房间选址)

`host.operator_mfa_key` 填运营验证器加密密钥，使用随机 32 字节的标准 Base64 编码。接收同一套运营账号的节点使用相同密钥，重启或恢复 PostgreSQL 时也需保留。配置密钥后开放绑定，`check-config` 用 `operator_mfa_configured` 报告状态。[绑定与恢复流程](BACKEND.md#运营二次验证)

`host.cpu_profiling` 默认关闭。设为 `true` 后，具有 `hosts.profile` 权限的管理员可在该节点采集短时 Go CPU profile。可在 `check-config` 查看实际开关。[采样与下载接口](HOST_RESOURCES.md#go-cpu-采样)

`network` 的 `poll_interval` 决定服务端网络循环的轮询周期，`join_timeout` 是新连接等待入房的期限，两者及 `host.drain` 使用 Go 的时长字符串，例如 `"2ms"` 或 `"5s"`。`max_rooms`、`max_connections`、`max_messages_per_poll` 控制单个宿主的资源上限。

### 两套 Windows 发行包交叉验收

在两个独立构建目录中分别生成 Windows x64 原生库和 Go 宿主，并以 `client/export-playtest.ps1 -Release <发布键>` 导出各自的客户端 ZIP。每套输入使用导出时原生库的同一份二进制，测试会检查两套客户端清单、Go 程序与原生库的摘要各自不同。保留测试产物可放在临时工作树中，以免影响正式导出目录。

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 `
  --release-pair 'C:/builds/a/client.zip' 'C:/builds/a/astra.exe' 'C:/builds/a/astra_native.dll' `
  --release-pair 'C:/builds/b/client.zip' 'C:/builds/b/astra.exe' 'C:/builds/b/astra_native.dll' `
  -- ./game/catalog -run '^TestRealtimeFingerprint' -v
```

验收使用临时 PostgreSQL 和四个实际宿主进程。双向互换原版 Go 程序或 C++ DLL 时，宿主在监听前因部署摘要错配而退出。双向互换客户端包内的 DLL 时，实际导出的客户端拒绝包。两套完整客户端各自能通过发行检查，连到另一套时因清单不符被拒绝。按房间查找触发跨宿主发席时，权威宿主按玩法指纹拒绝另一套发行入口，PostgreSQL 无新增席位。同一套发行入口随后能从其权威宿主领到票。[验收脚本](../../server/scripts/postgres_release.py)

本地复测从 `063208e` 和 `81f2c58` 各构建了一套 Windows 发行包，分别使用 MSVC Release `/O2` 和 `/O1` 编译原生库。Godot 4.7.2 导出的客户端 ZIP 和两套 Go 程序及 DLL 都以实际产物参与双向互换，全部断言通过。部署入口和排空流程按发行环境复测。

### 实战动作计时

需要诊断时，在房间宿主的 `host.combat_trace_file` 指定一个新 JSONL 文件，目录需已存在。相对路径按配置文件位置解析。每个宿主使用独立文件，文件已存在时启动会报错。开发演练入口 `cmd/arena` 使用 `-combat-trace <文件>`。`check-config` 报告 `combat_trace_enabled`。

采集默认关闭。启用时由后台写入，游戏循环按有限队列交付记录。文件最多保存 65,536 条服务端记录，正常停止时最后一行给出写入数和遗漏数。记录包含房间、epoch、Actor、动作序号、tick 和当前进程的单调时间。客户端采集方式和可重复的弱网验收见[实战动作计时](../network/ACTION_TRACE.md)。

### 每连接入站限额

`network.receive_quota` 同时限制单连接的消息数和载荷字节数，费用在 protobuf 解码前计算。新连接获得完整的突发额度，已用额度按每秒速率补充。配额与宿主每次轮询上限、房间每连接排队上限分别生效。

| 启动字段 | 默认值 | 作用 |
| --- | ---: | --- |
| `messages_per_second` | 1024 | 每秒恢复的消息额度。 |
| `bytes_per_second` | 1048576 | 每秒恢复的应用载荷字节额度。 |
| `burst_messages` | 256 | 连接最多可积累的消息额度。 |
| `burst_bytes` | 131072 | 连接最多可积累的字节额度，至少覆盖一条允许的最大入站消息（2240 字节）。 |

少量超额的不可靠移动或心跳可以丢弃。同一连接在一秒内第 33 次超额不可靠消息会触发过载关闭。可靠消息一旦超额即返回过载并关闭连接。客户端可以用原席位的重连令牌重发尚未确认的动作和逐步输入。用 `check-config` 查看实际配置，用运营 API 的 `receive_quota` 和 Prometheus 的 `astra_receive_quota_*` 计数器查看消息限额、字节限额、丢包和断开的累计结果。

### 每连接出站预算

正式房间宿主默认启用 `network.split_reliable_lanes`。在 `network.send_budget` 设置每席允许发给 GNS 的状态数据量，以及原生缓冲预留。两个配置均在启动时读取，`check-config` 显示生效值。`split_reliable_lanes: false` 可供单流对照，仍使用应用层字节预算。原生水位和保留空间在分流时生效。

| `network.send_budget` 字段 | 默认字节数 | 作用 |
| --- | ---: | --- |
| `state_bytes_per_second` | 262144 | 每秒恢复的可靠状态额度。 |
| `state_burst_bytes` | 49152 | 可靠状态额度上限，至少能容纳单条允许的最大状态消息，涵盖记录分包和依赖记录的事件批次。 |
| `realtime_bytes_per_second` | 262144 | 每秒恢复的可丢弃实时数据额度。 |
| `realtime_burst_bytes` | 81920 | 可丢弃实时额度上限，至少容纳一张完整的大型角色快照及外层分片。 |
| `native_state_pending_bytes` | 65536 | 原生状态 lane 中待发的字节上限，也须能容纳单条允许的最大状态消息。 |
| `native_control_reserve_bytes` | 65536 | 为控制消息预留的原生连接缓冲。 |

运营宿主详情的 `send` 和 Prometheus 的 `astra_send_*` 分别提供各类实际提交字节、可靠状态延期、跳过的实时发送机会、原生拒收、握手确认和队列峰值。队列时间峰值是 GNS 估计的待发时间。实际动作确认用客户端计时测量。[发包与实测](../network/SEND_SCHEDULING.md)

可选的 `host.record_directory` 指定回放目录，启动后为每个新房间分别录制，每房缓冲 64 个模拟步。默认关闭录制。[回放文件与校验](REPLAY.md)

`host.reward_commit_timeout` 默认 `"2s"`。它限定演练奖励在房间内提交 PostgreSQL 的等待时间，以及林地后台每次尝试写入 PostgreSQL 的期限。林地公开击倒前等待本地日志持久接收，已开始的磁盘提交需要等待其实际结果。普通移动和未产生奖励的攻击沿用内存计算。[奖励发布与恢复](BACKEND.md#战斗结算与交易)

| 启动配置 | 默认值 | 如何使用 |
| --- | --- | --- |
| `host.effect_journal_directory` | `"state/effects"` | 每个节点各有一个本地持久日志。相对路径从所加载的 JSON 所在目录计算；未使用配置文件时从工作目录计算。正式部署请指定持久卷目录。 |
| `host.effect_journal_max_pending` | `8192` | 本节点可同时等待后台处理的意图数，必须为正整数。林地同一房间同一 tick 的一组个人掉落占一项。 |

节点重启时使用原 `host.node`、原卷和对应的 PostgreSQL 业务库，即可重试尚未入库的意图。同一节点文件只允许一个进程使用。不同部署环境请分别设置日志目录，避免切数据库时把旧环境待交付的数据送入新库。迁移宿主时先停用旧进程并移交卷。若日志正在积压，仅备份 PostgreSQL 会漏掉已公开但尚待入库的结果。运营面板 API 提供积压、容量和最近的处理错误，Prometheus 提供 `astra_effect_journal_pending` 和 `astra_effect_journal_capacity`。[持久交付与调度](SCHEDULING.md)

### HTTP 入口代理

共享 HTTP 入口用各宿主的 `/readyz` 选择可接收流量的后端。每个宿主的 `host.public_api` 使用可固定路由到这台宿主的独立 HTTP 地址，供客户端及集群定位房间和带签名的宿主请求。宿主排空后，共享入口停止向它分发新的请求，固定地址继续服务旧房直到进程退出。代理应保留 `GET /v1/rooms/live` 的流式投递。宿主的 `host.public_udp` 填玩家可达的 GNS 端点，各权威房间按出票时的 UDP 地址接入。

反向代理后可在 `host.trusted_proxy_cidrs` 填实际可信代理的 IPv4 或 IPv6 网段，例如同机部署时的 `["127.0.0.1/32"]`。认证限流只有在直接连接来自受信地址时才读取 `X-Forwarded-For`，并从离宿主最近的一跳开始找到客户端地址。默认空数组使用直接连接地址。边缘代理应清理不受信来源提交的转发头，宿主监听只允许可信来源接入。[Traefik 转发头设置](https://doc.traefik.io/traefik/reference/install-configuration/entrypoints/#forwarded-headers)

Windows 本机联测使用真实 Traefik 的文件 provider、临时 PostgreSQL、两台房间宿主和 C# GNS 客户端。用 `--traefik` 指定已解压的官方 Windows 可执行文件。文件 provider 中的宿主清单由部署配置维护。回环测试覆盖代理转发与两台宿主公告的实际 UDP 端点，部署时还需核对公网 DNS、TLS 和防火墙可达性。[Traefik 发行包](https://github.com/traefik/traefik/releases/tag/v3.7.19) · [联测脚本](../../server/scripts/postgres_proxy_routes.py)

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --traefik C:/tools/traefik.exe -- github.com/kiroeko/astra-wanderer/server/platform/backend '-run=^TestAuth(ClientAddress|RateLimitSeparatesClientsBehindTrustedProxy)$'
```

## 可选邮件与 Steam 服务

`smtp.enabled` 开启密码找回和邮箱验证邮件。`steam.enabled` 开启 Steam 平台服务。两个开关默认关闭，启用时会校验服务参数。[玩家账号与邮箱](ACCOUNTS.md)

SMTP 的 `address` 填主机和端口，`from` 填发件地址，中继需要支持 STARTTLS。使用认证中继时填写 `smtp.user` 和 `smtp.password`。运营账号用用户名登录和使用管理员发放的重置码都可以在没有 SMTP 时使用。

Steam 的 `app_id` 填应用编号，`web_key` 填平台密钥，`products` 接受以商品编号为键的 JSON 对象，例如 `{"1001":{"currency":"USD","amount":199,"gold":25}}`。订阅计划、商户沙箱和对账游标也在同一份 JSON 配置。[退款、订阅与对账配置](COMMERCE.md#启动配置) · [平台身份与订单验单](BACKEND.md#平台身份与订单验单)

## 玩法与角色

`configs/config.launch.json` 明确选择随首发部署开放的模式。Compose 首次准备时读取该文件，并在本机启动 JSON 中填入数据库和端点。直接运行服务器时也可复制这份模板并填写自己的数据库。开发示例方便内测演练、农场、家园和云桥。[首发模式配置](../../server/configs/config.launch.json) · [Compose 准备](DOCKER.md#启动)

`gameplay.starting_character` 选择正式玩家共有的初始模板，默认 `vanguard`。`gameplay.starting_world` 选择玩家拥有的主地图，默认 `expedition`。地图目录的 `player_start` 决定出生位置，省略时用该地图的 `camp`。启动时会校验模板可直接初始化、地图支持个人世界且落点可走。`check-config` 会列出三个生效值。

| 启动字段 | 运行效果 |
| --- | --- |
| `gameplay.enabled_modes` | 本节点可以承载的玩法键列表。例如 `["arena","farm"]` 仅开放演练和农场。省略列表时启用内置玩法和当前地图目录中的非家园地图。显式列表至少一个键，每个键应存在且唯一。 |
| `gameplay.prefer_filled_rooms` | 快速加入公开房时优先填充的玩法键数组，例如 `["expedition"]`。仅接受已启用的顶层玩法。默认空数组。`check-config` 为每个玩法显示生效值。 |
| `host.exploration_config` | 探索地图目录文件的路径。省略时读取随程序编入的地图。启用的室内地图需要同时启用父地图，启用的传送门需要同时启用目的地。 [默认地图目录](../../server/game/exploration/layouts.json) · [地形层和预热配置](../network/WORLD_RESIDENCY.md#作者配置与预算) |
| 探索地图 `home` | 设为 `true` 时该地图作为根场景创建独立的持久家园，使用专门的来访和编辑权限。配置中省略父地图、敌人和战斗功能。后续开放时将地图键显式加入 `gameplay.enabled_modes`。 [家园准入](PLAYER_WORLDS.md#家园准入) |
| 家园地图 `furnishing` | `capacity` 定义最多同时摆放的数量，`items` 列出允许摆放的背包物品键 `item` 和显示名 `name`。林地家园默认可摆放 128 件。家具仍走正常的物品发放渠道。 [家园家具](PLAYER_WORLDS.md#家园家具) |
| `gameplay.character_templates` | 角色模板列表。每项含创角存档、星级、类型、固定武器外观、逐级属性、突破、技能与好感解锁。至少保留一个可直接创建的模板。带 `unlock_cost` 的模板可以花费指定道具获得。[角色模板](CHARACTER_GROWTH.md#作者配置) |
| `gameplay.growth` | 配置角色、光锥、圣物费用、突破门槛、经验材料类别与面额、装备、套装、重复获得和好感经验。省略时加载服务端样例配置。[作者配置](CHARACTER_GROWTH.md#作者配置) |
| `gameplay.arena_victory` | 演练击败目标 NPC 时，给每名参与角色发放 `gold` 和 `item`。可只写金币或只写物品，例如 `{"gold":40}`。金币和道具数量各不超过 1,000,000，至少一项大于零。 |
| `gameplay.arena_recovery` | 默认 `false`。将 `arena` 列为允许直接开房的特殊玩法，同时启用 `host.cluster` 后，可设为 `true` 以恢复原房间、角色席位和近期战斗状态。各宿主需使用相同玩法配置。接管条件和恢复窗口见 [权威房间检查点](REPLAY.md#权威房间检查点)。 |
| `gameplay.expedition_recovery` | 默认 `false`。启用时需要 `host.cluster` 和至少一个顶层远征地图。所有匹配入口和宿主使用相同配置后，个人世界的顶层房支持原房间接管。新宿主验证检查点、原席、访问权及已提交世界修订。超出检查点窗口或地图子房丢失时使用安全重进。 [个人世界恢复](PLAYER_WORLDS.md#断线与宿主更替) |
| `gameplay.combat_attribute_view` | 演练房向本席展示的 C++ 有效属性。默认包括 `attack_damage`、`attack_range` 和 `move_units_per_tick`。空数组关闭投影。最多 64 个不重复的名称，每个用最多 32 位小写 ASCII 字母、数字、下划线或连字符。未拥有的属性省略。选择参与房间发布指纹。 [状态图设计](../network/STATE_GRAPH_DESIGN.md#可扩展属性) |

模板 `initial.level` 为 1，初始经验、重复获得次数和命座均为零。当前战斗世界从 `initial.attributes` 读取 `max_health`（1 至 1,000,000）、`move_units_per_tick`（0 至 2,000）、`attack_damage` 和 `attack_range`（均为 0 至 1,000,000）。省略的战斗属性取相应世界的默认值。模板可以添加其他具名属性和玩法存档字段，例如 `attributes.fishing_luck` 或 `quests`。创角时原样保留这些字段，其计算语义由使用它的玩法定义。探索地图的守卫、阻挡和掉落读取所选地图目录。

省略 `gameplay.character_templates` 时，海军先锋（`vanguard`）由账号初始化发放，远射手（`farshot`）消耗两枚 `forest-mark` 获取。两者初始等级为 1，生命 200、移速 80、攻击 10、范围 1000。内置远射手可使用地图上编号为 9 的蓄力攻击。演练胜利默认发放 25 金币和 1 枚 `arena-medal`。多节点部署时，同一玩法的规则、模板、成长和奖励应随同一批配置部署。客户端访问的入口节点决定它可以看到和申请的模式，分配器跳过未启用该模式的候选宿主。

地图的 `world_objects` 可以通过 `interaction` 允许 `owner`、`editors` 或当前来访成员 `members` 操作，省略时允许 `editors`。配置 `player_xp` 时，`reward_to` 选择经验归实际操作者 `actor` 或房主 `owner`。省略时经验归操作者。[机关规则](../../server/game/exploration/world_objects.go)

给一组可重复操作的机关填写相同的 `reset_group`。复位作用于当前地图的这组物件，发起者需要满足组内各物件的交互权限。场景描述为客户端提供 `puzzle_resets`。`quest_only` 机关用于任务永久解锁，配置时留空 `reset_group`。机关奖励和已打开宝箱分别按第一次有效操作和领取回执保存。[谜题复位](GAMEPLAY_DESIGN.md#世界收集的所有权)

`initial` 是创角时写入的实例初始存档。启动校验和入房读取使用同一份等级、经验、成长、位置和战斗属性定义，自定义字段随实例保留。省略的战斗属性使用大厅、成长计算和模拟共用的玩法默认值，显式填写的 `0` 按该属性允许的取值处理。投射物授权始终按实例的模板键从服务器模板读取。[角色模板](../../server/game/roles/templates.go)

角色模板的 `element` 是战斗攻击附加属性，支持 `ice`、`fire`、`lightning` 和 `wind`。`path` 是策划定义的命途键。穿戴光锥要求光锥配置的 `path` 与角色一致。

### 活动与特殊玩法入口

以下是当前服务端读取的活动配置。[秘境玩法定义](../requirements/DUNGEONS.md) · [服务端与客户端接口](GAMEPLAY_DESIGN.md#秘境组队和回程)

`gameplay.activities` 按玩法键声明单人和联机入口。省略时，对已启用的 `arena`、`skyway` 和 `forest-trial` 自动开放单人及联机，两人即可开局。只有一席的模式默认只开放单人。传空对象可隐藏全部活动。

```json
{
  "gameplay": {
    "activities": {
      "arena": { "solo": true, "multiplayer": true },
      "skyway": { "solo": true, "multiplayer": true, "players": 2 },
      "forest-trial": {
        "solo": true,
        "multiplayer": true,
        "players": 2,
        "dungeon": {
          "entrances": [
            { "key": "camp", "map": "expedition", "position": { "x": 0, "z": 0 }, "radius": 1000 }
          ],
          "guard_profiles": {
            "north-warden": { "max_health": 160, "attack_damage": 12, "attack_range": 1100 }
          },
          "time_limit_seconds": 120,
          "load_seconds": 180,
          "quota": { "count": 3, "reset": "daily" },
          "lineup": { "slots": 2 },
          "reward": {
            "delivery": "station",
            "point": { "position": { "x": 3400, "z": 0 }, "radius": 850 },
            "stamina_cost": 40,
            "grant": { "currencies": { "gold": 10 } }
          }
        }
      }
    }
  }
}
```

`dungeon` 使用独立的临时地图。它用 `entrances` 配置本世界的入场位置和交互半径，入口地图必须启用且属于永久世界。入口、奖励点和机关都使用地图坐标单位。平面地图省略 `y` 或填 0，3D 地图可以配置非零高度。公开匹配按 `players` 开局，本世界组队采用该秘境的生效房间容量。启用宿主分组时，把秘境及其入口交给同一组宿主。[秘境组队与回程](GAMEPLAY_DESIGN.md#秘境组队和回程)

| 秘境字段 | 用途 |
| --- | --- |
| `guards` | 指定需击败的出生键。平面地图使用 `guard_spawn_keys`，3D 地图在各模拟区域的守卫条目内配置 `key`。战斗秘境省略时使用全部守卫。 |
| `guard_profiles` | 按出生键覆盖单只守卫的 `max_health`、`attack_damage` 和 `attack_range`。平面守卫还可配置 `move_units_per_tick`。3D 守卫使用固定出生位置和配置的近战攻击。 |
| `guard_health_percent`、`guard_damage_percent` | 在作者配置的守卫属性上统一应用百分比。默认 100，支持 100 至 100000。 |
| `interactions` | 剧情或解谜秘境的有序交互。每项声明 `key`、`position`、`radius`。 |
| `mechanisms` | 配置以机关当前状态判胜的解谜秘境。每项声明 `key`、`position`、`radius`，可用 `starts_active` 和 `target_active` 设置初始与目标状态，分别默认关闭和开启。最多 32 项。 |
| `stream_map` | 开启探索服务端的分区驻留。默认整图驻留，`max_actors` 须容纳全图守卫和编队角色。3D 客户端的地形流送继续使用地图的地形清单。 |
| `load_seconds`、`time_limit_seconds` | 入场等待默认 180 秒。挑战限时省略时不限时。 |
| `schedule` | `opens_at` 和 `ends_at` 使用 RFC 3339 时间。结束后给已确认的场次 `grace_seconds` 的宽限，默认 180 秒，随后统一回程。 |
| `unlock` | 配置 `quest` 的完成事件、已配置的 `objective`、指定 `entrance` 的交互，或 `cost` 解锁。入口交互可和消耗组合。 |
| `quota` | `count` 指定同账号在三种入场方式共用的领奖上限。`reset` 支持 UTC 零点的 `daily`、UTC 周一的 `weekly`、按开放时段的 `event`，留空为累计上限。 |
| `lineup` | `slots` 默认 3。`trials` 每项声明试用角色的 `key`、`template`、`profile`。`locked_slots` 按位置填写必须上场的试用角色键。空字符串和省略的位置开放选择。例如 `slots: 3`、`locked_slots: ["guide"]` 固定首位，另两位由玩家配置。 |
| `reward` | 必填 `delivery: "station"`、`point` 和 `grant`。可选的 `cost` 与发放均可包含一个物品栈和多种货币。`stamina_cost` 指定每人领取时额外消耗的账号体力，默认 0。 |

领奖消耗可写成 `"cost": {"item": {"key": "forest-mark", "quantity": 2}, "currencies": {"gold": 10}}`。 [个人领奖接口](GAMEPLAY_DESIGN.md#秘境通关与个人奖励)

一趟挑战选择守卫击杀、有序交互或机关状态三种通关条件中的一种。永久 3D 入口可随任务解锁，配置 `gameplay.worlds` 的 `lifetime: "permanent"`，由任务的 `unlock_worlds` 发放。秘境机关按场次保存。跨区加载和卸载保留本趟状态，另开场次恢复作者配置。

自定义活动以 `players` 指定联机开局人数，范围为 2 至该玩法的 `max_players`，省略时使用容量上限。公开匹配的秘境默认给每人 30 秒确认，使用 `matchmaking_confirmation_seconds` 可调整。秘境和小游戏使用独立临时场次。最后一位在线玩家离开后回收实例。

`gameplay.special_room_modes` 可显式列出允许玩家直接开房、预留和加入的特殊模式。默认空列表。活动和特殊房间使用不同入口，同一个模式只能选其中一种。主世界和任务通过各自的用例取票。[玩家的世界和玩法入口](../requirements/WORLDS.md#地图与活动入口)

### 世界与任务

`gameplay.worlds` 按顶层地图或玩法键配置 `record_changes` 和 `lifetime`。`lifetime` 取 `permanent` 或 `temporary`。副地图沿用父地图的世界策略。起始地图默认保存变化且永久存在。其他永久世界须在 `gameplay.worlds` 声明，再由任务的 `unlock_worlds` 解锁。配置为不保存变化的临时秘境每次新开使用同一份地图定义，最后一条玩家连接断开后结束，适用于单地图模式。

`room_variant` 引用任务独占的一张独立顶层地图。主线的平行场景和任务秘境默认使用 `record_changes: true`、`lifetime: "temporary"`。普通支线可配置是否保存临时场景的变化。通过地图目录配置该场景的怪物、机关、碰撞和外观。任务可用 `unlock_gates` 指定 `{ "world": "expedition", "map": "expedition", "gate": "ruins-gate" }`。对应的 `world_objects` 项开启 `quest_only`，并按地图维度填写 `opens_door` 或 `opens_volume`。任务完成时解除对应的阻挡。

`gameplay.quests` 声明 `main` 与 `side` 两类任务。普通主线须配置 `interact`，入口使用玩家自己的永久地图，节点沿用该世界及其副地图，或使用主线专用场景。支线可用 `manual` 在领取后手动进入、`on_accept` 在领取时开始参与，或用 `interact` 指定交互入口。支线省略 `entry` 时默认手动进入。内置林地巡查采用领取即进入。新手教程随账号创建接取并进入，节点使用起始地图。[任务流程](../requirements/QUESTS.md#任务与参与) · [世界与地图](../requirements/WORLDS.md)

```json
{
  "trigger": "interact",
  "location": {
    "mode": "expedition",
    "interaction_key": "ruins-guide",
    "position": { "x": -1500, "z": -10500 },
    "radius": 500
  }
}
```

`requirements.min_player_level` 检查当前可用的玩家等级，计入突破门槛。`requirements.regions` 要求已解锁列出的永久世界。单个区域可同时指定 `map` 与 `gate`，要求该世界的指定门已开启。等级和区域条件全部满足才可接取。`reward` 可配置 `items`、`currencies` 或两者，任务完成时直接发到共享背包。`player_xp` 随完成提交。

```json
{
  "requirements": {
    "min_player_level": 15,
    "regions": [{ "world": "expedition", "map": "expedition", "gate": "ruins-gate" }]
  },
  "reward": { "items": [{ "key": "ruins-token", "quantity": 2 }], "currencies": { "gold": 50 } },
  "steps": [
    { "key": "report", "mode": "expedition", "text": "向遗迹向导回报",
      "interaction": { "key": "ruins-guide", "position": { "x": -1500, "z": -10500 }, "radius": 500 },
      "required_items": [{ "key": "ruins-pass", "quantity": 1, "consume": true }] }
  ]
}
```

每个节点可以配置一类目标。对话填写 `scene` 与 `dialogue`，到达位置用 `reach`，交互用 `interaction`，击杀数量用 `defeats`，持久机关目标用 `world_objects`。服务端核对交互键、位置和可达条件。位置和半径使用地图坐标单位，省略 `y` 时取零。`area.bounds` 使用 `min`、`max` 的 X/Z 范围，3D 地图同时填写 `min_y` 与 `max_y`。共享世界内有活动区的任务需要在区内配置一座系统解锁的信标，供复活及安全重进使用。

`required_items` 可以独立作为节点条件，也可以与上述目标并用。每项使用背包物品键 `key` 和正整数 `quantity`，最多 16 项且键各异。重要物品的数量为 1，材料和食物可填写 1 至 999。默认核对背包实存，填写 `consume: true` 时在节点推进事务内消耗对应数量。任务秘境在入场前核对，通关结算时再核对并应用消耗。[任务道具和事务](GAMEPLAY_DESIGN.md#任务来源和玩家目标)

`guard_spawns` 可筛选击杀目标，使用 2D 地图的 `guard_spawn_keys` 或 3D 地图的 `simulation.regions[].guards[].key`。专用探索任务也可用 `stage_guard_spawns` 指定每个节点启用哪些出生点。任一节点填写后，全任务启用阶段筛选，省略名单的节点为空场景。击杀节点需要启用相应出生点。若另填 `guard_spawns`，目标应包含在本节点启用的出生点中。[任务阶段与模拟](GAMEPLAY_DESIGN.md#任务来源和玩家目标)

任务秘境使用 `room_variant`、`dungeon` 挑战配置和最后一个 `dungeon_clear: true` 节点。该节点的 `mode` 使用 `room_variant`。此前节点使用永久地图。`dungeon` 配置守卫、有序交互或机关状态中的一类目标，可配置限时和流式加载。准入由任务控制，场景容量为一席，奖励使用任务的 `reward`。普通秘境的排期、领奖次数、入口、选队与兑换模板归独立活动配置。[两种秘境入口](GAMEPLAY_DESIGN.md#任务来源和玩家目标)

### 成就与通行证

`gameplay.objectives` 是账号目标的启动配置。`kind` 取 `achievement` 或 `battle_pass`。每个目标有独立的 `key`、显示 `name` 和正整数门槛 `target`。同一成就只能配置一个条件，用 `event` 累计行为，或者用 `stat` 检查存档数据。

| 条件 | 统计口径 | 可选筛选 |
| --- | --- | --- |
| `event: guard_defeat` | 服务器确认的探索及秘境守卫击杀。每个有贡献的账号一份计数。 | `map` 地图键。要按 `source` 选出生点时，同时指定地图。出生点用 `guard_spawn_keys`，3D 地图未设显式出生键时用守卫的 `key`。 |
| `event: collection_claim` | 成功开箱或采集一次。 | `map` 和该地图的节点键 `source`。 |
| `event: chest_open` | 成功开启一个宝箱。 | `map` 和该地图的宝箱键 `source`。 |
| `event: world_object_activate` | 成功激活一个世界机关。 | `map` 和该地图的机关键 `source`。 |
| `event: quest_complete` | 一次任务完成。 | `map` 为完成节点的地图键，`source` 为任务键。 |
| `event: dungeon_clear` | 秘境通关名单内的账号各记一次。 | `map` 为秘境键。 |
| `stat: player_level` | 存档当前的玩家等级，应用已完成的等级突破。 | `target` 为 1 至 60。 |
| `stat: owned_characters` | 账号已获得且拥有的角色数。 | `target` 为所需角色数。 |

事件条件可选填 RFC 3339 的 `starts_at` 和 `ends_at`。行为发生时间落在包含起点、排除终点的区间才计入。可设置 `min_player_level`，取 1 至 60，达到等级后发生的有效行为才推进该条件。行为本身若刚好使玩家升到门槛，下一个有效行为开始计入。无时段与等级门槛的永久事件成就可读已保存的历史累计。换赛季或更换目标条件时使用新键。成就的 `reward` 必填，为 1 至 16 种物品及各自数量。同一物品用一条记录填写总数量。通行证仍配置事件条件。

```json
{
  "key": "first-chest",
  "name": "初次寻宝",
  "kind": "achievement",
  "event": "chest_open",
  "target": 1,
  "reward": [{"key": "forest-mint", "quantity": 3}]
}
```

```json
{
  "key": "season-one-forest",
  "name": "林地巡守",
  "kind": "battle_pass",
  "event": "guard_defeat",
  "map": "expedition",
  "source": "camp-trail",
  "target": 5,
  "starts_at": "2026-12-01T00:00:00Z",
  "ends_at": "2027-01-01T00:00:00Z"
}
```

### 玩家等级和世界等级

`gameplay.player_progression.experience_thresholds` 有 60 个整数，对应等级 1 至 60，从 `0` 开始严格递增。省略时使用内置曲线。`breakthrough_quests` 将 `"10"`、`"20"`、`"30"`、`"40"`、`"45"`、`"50"`、`"55"` 各映射到一个不同的任务键。默认 `level-breakthrough-<等级>` 是初始地图的营地确认任务，策划可提供同名任务，或指定完整的自定义映射。任务需能由玩家接取，每个突破完成一次。

任务、采集节点和地图机关的 `player_xp` 指定权威结果提交时增加的玩家经验。满级后的经验按 `overflow.currency` 和 `overflow.experience_per_credit` 换成账号货币，默认每点经验给 1 点 `player-exchange`。`GET /v1/quests` 标出突破任务的 `breakthrough_level` 和未达门槛时的 `locked` 状态。

`GET /v1/player-save` 提供玩家等级、世界当前档、最高解锁档和下次允许改档的时间。世界等级为 1 至 8。房主通过 `PUT /v1/player-save/world-level` 提交 `{"level":2}` 确认调整。成功手动改档和完成新档突破均重开 24 小时冷却。[等级与突破规则](../requirements/PROGRESSION.md#玩家等级与经验)

### 玩家资料卡与体力

`gameplay.profiles` 的 `default_avatar`、`default_background` 和 `rename_item` 分别是默认头像键、默认背景键和改名道具键。默认使用 `default-avatar`、`default-background` 和 `rename-card`。`distribute_rename_item` 首版保持 `false`，禁用该物品的发放。改名事务仍可消耗已到账的物品。`cosmetics` 按 `avatar`、`background`、`frame`、`title` 声明各类可解锁内容的键数组。自定义配置时，所选默认头像和背景须列在各自类别中。[资料卡接口](GAMEPLAY_DESIGN.md#玩家资料卡)

`gameplay.stamina` 的 `natural_cap` 和 `daily_recovery` 默认是 300 和 400。自然上限必须为正数，每日恢复量必须为 10 的正整数倍。`consumables` 将背包道具键映射到单件恢复的点数，默认 `stamina-tonic` 恢复 60 点。显式配置 `gameplay.stamina` 时应填写当前上限、恢复量和所用道具。可选的 `phases` 按 RFC 3339 的 `starts_at` 升序列出后续阶段，每个阶段填写新的 `natural_cap` 和 `daily_recovery`。跨阶段补算体力时，各时段按当时的数值结算。部署时为共用数据库的节点使用相同阶段表。[体力接口](GAMEPLAY_DESIGN.md#账号体力与大世界-boss)

### 开放世界遭遇强度

`gameplay.world_combat` 为有守卫的永久探索地图设定增幅。策划可用地图的 `encounter_scaling` 覆盖该地图的数值。字段取 `0` 到 `100`，表示每升一档或每多一名在线玩家，在单人一档的基础上增加多少百分点。生命和伤害的等级增幅与人数增幅相加，决定该次遭遇的整数属性。固定 `drop` 的数量随世界等级调整，四舍五入为整数，每份最多 10,000。分档掉落表直接提供各档的数量范围。

| 字段 | 默认值 | 作用 |
| --- | ---: | --- |
| `health_per_level` | 25 | 每升一档增加的守卫生命上限 |
| `damage_per_level` | 15 | 每升一档增加的守卫攻击伤害 |
| `drop_per_level` | 50 | 固定 `drop` 每升一档增加的个人掉落数量 |
| `health_per_extra_player` | 30 | 每增加一名已连接玩家增加的守卫生命上限 |
| `damage_per_extra_player` | 0 | 每增加一名已连接玩家增加的守卫攻击伤害 |

省略整个对象时使用表中的默认值。提供对象时，省略的单项取 `0`。例如默认规则下，二档双人的生命上限为基础值的 155%，伤害为 115%，每份掉落为 150%。[玩法时机](../requirements/PROGRESSION.md#世界等级与多人战斗)

### 背包与货币

在 `gameplay.inventory.limits` 中设置背包的分类格数，在 `gameplay.inventory.items` 中按物品键声明类别和重要物品的销毁保护。未填写时使用首发默认上限。各节点使用相同内容。地图的普通地面掉落和采集物配置为材料。[完整配置与接口](INVENTORY.md#配置)

### 商城兑换

`gameplay.shop` 配置可用账号货币兑换的商品。每项填写唯一 `key`、显示 `name`、币种 `currency`、十进制字符串 `price` 和奖励 `reward`。奖励可包含多个常规道具和币种，启动校验会拒绝含唯一重要物品的商品。道具数量为正整数，货币数量也写成十进制字符串。可选的 `starts_at` 和 `ends_at` 使用带时区的 RFC 3339 时间，开始时刻可兑换，结束时刻起关闭。

```json
{
  "key": "traveler-supply",
  "name": "旅人补给",
  "currency": "duplicate-credit",
  "price": "20",
  "reward": { "items": [{ "key": "enhancement-ore", "quantity": 5 }] },
  "starts_at": "2027-01-01T00:00:00+08:00",
  "ends_at": "2027-01-08T00:00:00+08:00"
}
```

商品的币种键与重复获取角色或满级溢出经验实际发放的币种一致即可。各宿主读取相同的启动配置。已提交的兑换保留当时的价格和到账明细，供同一请求重试。[商城接口](GAMEPLAY_DESIGN.md#商城兑换) · [商城需求](../requirements/SHOP.md)

### 永久地图的奖励

地图的 `world_loot` 可在地图范围内声明八档掉落表，档位键为 `"1"` 至 `"8"`。各档可以是空数组。配置 `world_loot` 时，地图默认奖励由它提供。`guard_loot` 各项用 `guard` 和 `ranks` 为指定守卫覆盖默认表。`guard` 从 1 开始，平面地图按 `guards` 顺序，3D 地图按模拟区域及其中守卫的顺序。每档物品键唯一，`probability` 取 0 至 10000，10000 必出。`min_quantity` 和 `max_quantity` 都包含在抽取范围中，取 1 至 10000。`direct: true` 的条目在战果入账时直接放进背包。

地图的 `boss_rewards` 各项配置 `guard`、交互 `radius` 和奖励 `items`，每项奖励由 `item`、`quantity` 组成。交互半径取 1 至 5000 个地图单位。免费兑换省略全部费用。`stamina_cost`、`cost.item`、`cost.currencies` 可以组合，兑换事务按同一份配置扣费并发奖。Boss 的刷新由奖励点决定，配置 Boss 的出生点时省略 `guard_spawns.*.respawn_seconds`。奖励点开放 60 秒，全员领完或到期后 10 秒刷新 Boss。[大世界 Boss 领奖资格](../requirements/EXPLORATION_REWARDS.md#大世界-boss-领奖)

`gameplay.food.items` 绑定背包物品 `item` 和效果 `effect`。用 `scenes` 选择 `world`、`dungeon` 或 `home`，用 `target` 选择当前操控的存活角色 `active`、出战队内存活角色 `living` 或倒下角色 `downed`。用 `allow_in_combat` 决定战斗中能否使用。家园内允许按配置使用只提供 Buff 的食物，冒险生命状态沿用存档。省略 `food` 时使用太阳煎蛋定义。已声明的食物在背包中使用 `food` 类别。

`gameplay.food.effects` 是食物和技能共用的效果目录。用 `health` 配置回复点数，或同时用 `revive: true` 配置倒下角色的复活生命。`buff` 定义 `key`、`duration_seconds`、`attack` 或 `defense`，其中减伤按固定点数扣除。可选的 `max_stacks`、`exclusive_group` 和 `priority` 设定叠层与互斥。`block_reapply` 用于太阳煎蛋这类限制，生效期间保持原到期时间。地图的 `skill_effects` 可用动作编号引用同目录的效果，例如 `{"8":"herbal-recovery"}`。配置的效果在该动作正式释放后作用于施放者，复活效果由可选择倒下角色的入口调用。[食物与战斗效果](GAMEPLAY_DESIGN.md#食物与战斗效果)

每个角色可同时保存 16 层未到期的食物 Buff。其中包含用于重复复活限制的层。达到总量后使用需要新增一层的食物会被拒绝，库存保留。刷新已有层沿用该效果的叠层规则。[满编入场与配队数据验证](../../server/game/combat/timed_buffs_test.go)

`collection_nodes` 用 `kind: "chest"` 配置房主一次性宝箱，用 `kind: "gather"` 配置共享冷却的采集点。采集点填写 `respawn_seconds`，每次成功固定发放 `reward.item` 的 1 件。宝箱用 `reward.item` 和 `reward.quantity` 指定固定奖励。3D 节点用 `height` 提供高度，平面地图为零。

### 重生信标

地图的 `revival_points` 定义信标。每项配置 `key`、`position` 和 `radius`，三维地图用 `height` 给出 Y。半径取 1 到 5,000，单位与地图相同。守卫出生点须在安全区外。`automatic: true` 由系统在入场时启用，其余信标由房主在范围内交互解锁。`hidden: true` 将信标从公开地图的显示清单中隐藏。永久主地图可按起点配置隐形系统信标，未单独配置时由地图起点生成。专用任务地图必须显式配置一处可用的系统信标。范围重叠时按最近中心及地图配置顺序选择。[三维地图与落点](../network/SPATIAL_WORLD.md#永久地图与安全落点)

信标按范围即时回血。`monster_exclusion_zones` 用相同的坐标、半径配置单独的怪物禁区。`recovery_hazards` 配置地图内的 `bounds`，原因 `cause` 支持 `fall` 和 `drown`，只用于主世界的意外恢复。

## 房间频率和容量

探索地图的 `record_grid.cell_size`、`radius` 和 `idle_grace_ticks` 随地图目录在启动时载入。内置林地使用 8,000 单位格宽、1 格订阅半径和 60 tick 的休眠宽限。地图选区与本节的网络发布频率可独立配置。[地图目录中的九宫格配置](../network/OPEN_WORLD_AOI.md#服务器何时让区块休眠)

`room_defaults` 定义所有模式的房间参数。`modes` 按模式键覆盖指定字段。内置模式包括 `arena` 和 `farm`，探索模式使用当前地图目录注册的键。演练最多有 2 个玩家。探索模式省略 `modes.<地图键>.max_players` 时，取地图 `capacity` 与 `room_defaults.max_players` 的较小值。内置林地默认 8 席，石室默认 2 席。

在部署的启动 JSON 中为每张探索地图设置 `max_players`，例如 `"modes": {"expedition": {"max_players": 6}, "forest-chamber": {"max_players": 2}}`。项目默认读取 `server/configs/config.local.json`，用 `-config ./settings.json` 可指定另一份。个人世界的总人数使用顶层房间容量，子地图在总人数以内还有自己的容量。探索配置允许填 1 至 64 席，实际组合还需通过实体和网络预算校验。探索战斗每席可有最多三个同时驻留的编队角色，`max_actors` 还需覆盖同时驻留的守卫。地图配置 `forbid_character_switch: true` 时锁定玩家的主动切换，角色阵亡后仍由服务端按编队顺序寻找下一位存活角色。`check-config` 会显示各地图的生效值。容量参与房间族的发布指纹，集群为同一房间族发票及承载模拟的节点使用相同配置。[个人世界席位](PLAYER_WORLDS.md#访客与持久写入)

| 字段 | 单位与用途 |
| --- | --- |
| `ticks_per_second` | 权威模拟每秒 tick 数。客户端从入房基线取得同一频率。 |
| `move_interval_ticks`、`snapshot_interval_ticks` | 两次连续发送之间的 tick 数。实际 Hz 等于模拟 Hz 除以间隔。 |
| `record_interval_ticks` | 两次自动发布可靠玩法记录之间的 tick 数。默认 `1`。设为 `0` 时，由可信服务端代码主动发布，入房和重连仍发送完整基线。 |
| `record_projection_interval_ticks` | 可丢弃字段的发送间隔。默认 `0`，随可靠记录的发布节奏。正值使用独立的 tick 间隔。玩法通过状态 Schema 按字段启用。 |
| `move_timeout_ticks`、`resume_ticks` | 持续输入停止后保持方向的时间，以及断线后的席位保留时间。 |
| `rewind_ticks`、`max_view_extrapolation_ticks` | 服务端历史窗口和接受的视图外推上限。 |
| `max_action_age_ticks`、`max_action_lead_ticks` | 玩法动作允许迟到或提前的 tick 数。 |
| `max_players`、`max_actors`、`max_events_per_tick` | 单房席位、权威实体和单 tick 输出事件上限。 |
| `inbox_size`、`peer_inbox_size`、`reliable_queue_size`、`result_history_size` | 房间收件容量、单连接积压、可靠发件队列和结果缓存上限。 |
| `input_queue_size`、`inputs_per_tick` | 每席位逐步输入队列容量和每个权威 tick 消费的最大帧数。容量设为 0 可关闭该通道。 |

远征启动时按生效席位、守卫容量和技能时序计算最坏情况下的在途投射物和同 tick 事件，并自动提高 `max_events_per_tick` 到所需值。飞行时间长于冷却的技能会为同席多发在途预留空间。运行中所有合法施放都有各自的空间。配置组合超出区域记录或可靠数据包容量时，`check-config` 会报告需要调整的地图和预算。多房间可分布到多个宿主，单个房间仍由一个宿主推进。 [远程攻击配置](../network/WORLD_RESIDENCY.md#远程攻击配置)

默认模拟为 60 Hz，移动间隔 2 tick 即 30 Hz，快照间隔 3 tick 即 20 Hz，每个 tick 都可发布有变化的可靠玩法记录。要让农场使用 30 Hz 模拟、30 Hz 移动发送、15 Hz 快照及 5 Hz 记录发布，可写 `"modes": {"farm": {"ticks_per_second": 30, "move_interval_ticks": 1, "snapshot_interval_ticks": 2, "record_interval_ticks": 6}}`。`check-config` 和运营宿主配置报告同时显示 `record_interval_ticks` 与 `record_hz`。手动发布模式两项均为 `0`，正值的 Hz 是检查发布的频率，记录无变化时不会发送补丁。同一补丁的分片可以跨多个 tick 发送。[记录发布协议](../network/PROTOCOL.md#记录发布节奏)

手动模式下，依赖记录的可靠事件仍受每席 256 批及 1 MiB 的等待预算约束。房间可主动发布以释放已满足条件的事件。[事件等待规则](../network/PROTOCOL.md#状态和效果的顺序)

例如，一个 60 Hz 的房间可用 `"record_interval_ticks": 12, "record_projection_interval_ticks": 3`，每秒检查 5 次可靠记录和 20 次可丢弃字段。`check-config` 和宿主配置报告提供原始配置 `record_projection_interval_ticks` 与启动时等效频率 `record_projection_hz`。两种间隔均为 `0` 时，发布由可信 Go 调用安排。[字段声明和客户端接入](../network/STATE_SCHEMA.md#可丢弃字段)

以 tick 为单位的窗口换算为秒后随模拟频率变化。例如要在 30 Hz 保持 15 秒重连窗口，还应设置 `resume_ticks` 为 450。客户端主动发送心跳的周期、应用层静默期限和插值缓冲可在 C# SDK 的 `ClientOptions` 中调整。[网络协议](../network/PROTOCOL.md)

演练与探索的原生移动、攻击前摇、冷却和内置攻击 Buff 以 60 Hz 为策划基准，建房时按实际模拟频率换算为整数步数与位移。比如角色基础移速为 80 时，在 30、60、120 Hz 分别每步移动 160、80、40 个单位，一秒直行都为 4800 个单位。其他移速和时长受整数取整影响，客户端从权威状态取得换算后的速度。

## 匹配与存档

`matchmaking_properties` 按模式键声明可用于匹配的数值属性。`storage_indexes` 按现有存档集合声明索引，每项包含 `name`、点分 `path` 和 `kind`（`number` 或 `string`）。对应键的数组整体覆盖默认声明，空数组清除该键的默认项。新启动的宿主使用这份声明，集群中服务同一模式的宿主应使用相同的声明。

每个存档索引可附 `filter`。例如以下索引只收录已发布且等级至少为 10 的对象，并按这些对象的 `summary.title` 建立字符串索引。

```json
{
  "storage_indexes": {
    "profile": [{"name":"published_titles","path":"summary.title","kind":"string","filter":[
      {"path":"summary.published","op":"eq","value":true},
      {"path":"summary.level","op":"gte","value":10}
    ]}]
  }
}
```

`exists` 只填写 `path` 和 `op`。其余操作需填写 `value`，每项值最多 1,024 字节，数字最多展开到 256 位。运行中的宿主依据数据库已提交的规则写入索引，同名索引需要相同条件，条件顺序不影响匹配。[索引行为](BACKEND.md#按对象条件进入存档索引)

`matchmaking_string_properties` 按模式声明一个属性名到枚举值数组的字典。例如 `"matchmaking_string_properties":{"arena":{"role":["healer","fighter","scout"],"locale":[]}}`。空数组允许任意合法值。每个模式最多声明 8 个属性，每个枚举最多声明 16 个不同值。属性名最多 24 个字符，接受小写 ASCII 字母、数字、下划线、连字符和点。值最多 48 个字符，可使用相同字符以及大写 ASCII 字母。所有承担同一模式的宿主应部署相同声明。[匹配请求](BACKEND.md#匹配经济与社交)

`matchmaking_confirmation_seconds` 按模式设置自动匹配的确认时长。例如 `"matchmaking_confirmation_seconds":{"arena":15}`。1 至 120 秒要求每位玩家在分配席位前确认，缺省和 0 保留立即分配。客户端可使用确认 API 处理接受、拒绝和过期状态。[匹配确认](MATCHMAKING.md#匹配确认)

`matchmaking_wait_stages` 按模式设置等待阶段。每张票按自身入队时间选择阶段，阶段可以逐步降低目标人数或扩大等级范围。`check-config` 与运营台「宿主启动配置」会列出自定义阶段。参与同一模式匹配的宿主应使用相同的启动规则。[阶段字段与示例](MATCHMAKING.md#等待阶段)

## 运行时设置

打开 React 运营台的「运营配置」。其中「服务器运行设置」列出集群当前值、范围、默认值和作用时机，可直接调整匹配队列容量及新票据有效期，并进入当前节点的房间准入管理。节点排空沿用顶栏的节点选择与排空操作。「业务配置版本」提供定时和账号灰度发布。[运营台](../admin/README.md)

服务端从 `GET /v1/admin/runtime-settings` 返回运行设置目录。拥有运营权限的会话用 `PUT /v1/admin/runtime-settings/{key}`、请求体 `{"value": 45}` 和 `Idempotency-Key` 发布。值、修订号及审计在同一 PostgreSQL 事务内提交，其他节点后续提交的新匹配申请直接读取。正在重试的既有票据可按原请求找回。

| 键 | 默认与范围 | 生效时机 |
| --- | --- | --- |
| `matchmaking.queue_limit` | 每种玩法默认 1,024 组，范围 0 至 4,096 | 新申请按本玩法的活跃票据数检查上限，0 表示暂停接单。已入队票据继续推进。 |
| `matchmaking.ticket_seconds` | 默认 180 秒，范围 10 至 3600 | 计算新票据的过期时间时。 |

### 单模式准入急停

查询 `GET /v1/admin/runtime-settings/modes` 需要 `runtime.read`。返回当前宿主配置的模式及其集群准入状态，按模式键排序。每项含 `mode`、`paused` 和设置过状态时的 UTC `changed_at`，默认开放。

使用 `runtime.write` 权限调用 `PUT /v1/admin/runtime-settings/modes/{mode}`，携带 `Idempotency-Key`，请求体例如 `{"paused":true,"reason":"排查入房故障"}`。恢复使用新的幂等键和 `"paused":false`。暂停、审计和幂等收据在同一个 PostgreSQL 事务提交。任何宿主重试时都会返回原收据，更改同一请求键的参数返回 409。

- 急停提交后，目标模式拒绝新建房间、直接或自动入房的新席位、新的匹配申请和匹配席位。新房间和席位的数据库提交点会复核模式状态。进入目标模式的房内传送也受准入限制。公用入口返回 HTTP 409 `mode_paused`。其他模式继续接受新玩家。
- 急停前已经提交的分配可能稍后收到响应。现有房间继续推进 tick、战斗和结算。有效房间票据仍能用于连接，同一授权会话可以找回原票据，过期后在急停期间不会续发。已经进房的角色仍用原重连凭据。已开始的房内传送可完成或重试。
- 已排队、待确认或待分配的匹配票据保留原截止时间。玩家可以查询、确认或取消，宿主继续清理过期票据。恢复后只推进还有效的匹配。已发放的匹配入房凭据按原到期时间使用。

模式急停由 PostgreSQL 跨宿主协调，适用于同库运行的宿主。房间每 tick 的模拟路径保持独立。[准入实现](../../server/platform/services/rooms/admission/admission.go) · [双宿主与并发验收](../../server/platform/backend/mode_admission_postgres_test.go)

## 玩法配置发布

玩法通过 `store.Configs.Register(ctx, configs.Definition{…})` 登记配置键、JSON Schema 和可选的完整默认值。默认使用 JSON Schema 2020-12，定义可引用自身片段和内置的元 schema。发布值与默认值沿用配置对象的大小限制，并使用 PostgreSQL JSONB 支持的数值范围。所有宿主读同一库时使用同一份登记。重复登记相同定义成功，同名不同定义会报冲突。要改变已登记键的结构，请使用新键。

发布、重置和运行设置由配置服务持久化。运营后端锁定操作者账号后，在同一事务提交配置收据、审计与适用的主题修订。定时生效记录由宿主共同处理，每次最多领取 128 条并按配置键更新修订。Redis 将已提交的修订提示转发给其他宿主，接收宿主按玩家账号从 PostgreSQL 查询适用的值。[配置服务](../../server/platform/services/liveops/configs) · [Redis 双宿主回归](../../server/platform/backend/config_redis_postgres_test.go)

运营在「运营配置」选择已注册键即可查看字段要求和默认值。简单对象可逐字段输入，复杂结构可直接编辑 JSON。服务端校验发布内容及 PostgreSQL 存储后的值，错误会指出字段。通过后写入发布历史和审计。未注册的键继续接受通用 JSON 对象。

玩家从 `GET /v1/configs/{key}` 读取适用的发布。玩法可调用 `store.Configs.Read`，或在已有数据库事务内使用 `store.Configs.ReadTx`。服务端按生效时间从新到旧查找，同时检查发布的受众条件和账号的稳定灰度桶。没有适用发布或选中值不符合当前契约时返回默认值，响应带 `"default":true` 和空发布 ID。没有默认值时返回 404。运营台通过 `GET /v1/admin/config-definitions` 读取规则和默认值，需要 `configs.read`。

共耕农场已登记 `farm-harvest`。默认值为 `{"turnip_quantity":1}`，可发布 1 至 20 的整数。服务端在成功采收、写入库存和收据的同一个事务中取该账号的有效值。重复请求返回原收据。模拟频率仍由启动 JSON 决定。[验证用例](../../server/platform/backend/config_contracts_postgres_test.go) · [双宿主与客户端联测](../../server/scripts/test_postgresql.py)

### 玩家分群

玩法在宿主启动时通过 `store.Configs.RegisterSegments` 注册分群。规则是可信 Go 代码定义的 PostgreSQL 布尔表达式，可读取账号别名 `a`、相关玩法表和统一的 `segment_time.as_of`。外部受众可以由玩法同步到自己的表，再由规则查询。平台核对同库各宿主的规则摘要。修改规则时使用新 ID，仍在使用的发布继续由原 ID 的规则处理。当前游戏登记了已创角玩家、游客和最近七天注册的玩家。[游戏规则](../../server/game/account_segments.go)

分群候选为当前可用的玩家账号。人数、单账号判定和成员目录都直接读取 PostgreSQL。成员分页按账号 ID 续读，并在游标中保持首屏的时间基准。后续页仍读取当前成员状态。可信 Go 可用 `store.Configs.ForEachSegmentBatch` 逐批处理，回调在数据库查询完成后运行。

| 运营入口 | 权限和返回值 |
| --- | --- |
| `GET /v1/admin/segments` | `segments.read`，返回已注册的 ID 和描述。 |
| `GET /v1/admin/segments/{id}/count` | `segments.read`，返回 `count` 和 UTC `as_of`。 |
| `GET /v1/admin/segments/{id}/members?after=&limit=32` | `segments.read` 及 `accounts.read`，返回成员的账号 ID、显示名、注册时间及分页时间。每页最多 100 个成员，游标只适用于原分群。 |
| `GET /v1/admin/config-segments` | `configs.read`，供配置发布编辑器读取分群目录。 |

`POST /v1/admin/configs` 可选传入 `segment_id`。发布范围选全服时省略该字段。指定分群时，玩家须同时符合分群规则并命中 `rollout_percent`。灰度使用原有的配置键与账号稳定分桶，同一个账号加入分群后仍使用原来的桶。运营发布历史和审计显示分群，玩家配置响应只包含生效值和版本信息。服务器运行设置的范围仍是集群。[跨宿主发布与权限](../../server/scripts/postgres_segments.py) · [判定和定时回归](../../server/platform/backend/config_segments_postgres_test.go)

### 批读和订阅

`GET /v1/configs?after=&limit=32` 按键排序返回当前账号可用的配置和键游标 `next`。每页最多检查 32 个键。没有生效值或默认值的键省略，空页也可能返回下一页游标。C# SDK 对应 `ConfigsAsync`。

`GET /v1/live/configs?key=farm-harvest&key=festival` 可订阅 1 至 16 个不同的键。每个键先收到 `config` 快照。即时发布、定时发布生效和恢复默认时，宿主会按当前分群和灰度重新解析，并推送适用发布的变化。独立的成员资格变化在下次读取、重连或相关配置发布事件中重新判定。响应 `{key, release, snapshot}` 中，`release:null` 表示该键无可用值。C# SDK 通过 `ConfigsLiveAsync` 读取，取消枚举会关闭订阅。[SDK 联测](../../client/network/Astra.Network.Tests/ConfigLiveChecks.cs)

### 恢复默认

运营可在配置编辑器选择键并点击「恢复默认」，或用 `configs.write` 权限调用 `DELETE /v1/admin/configs/{key}`，附 `Idempotency-Key`。重置立即对全部账号生效。此前的发布和排期留在历史中，生效查询只考虑重置后新发布的版本。已有默认值时返回默认值，无默认值时该键读为 404。重复请求返回同一条重置记录，审计仅记一次。[回归测例](../../server/platform/backend/config_lifecycle_postgres_test.go)
