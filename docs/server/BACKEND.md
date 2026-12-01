# Astra Wanderer 后端

Go 服务端负责账号、房间和持久化。Godot 通过 HTTPS 完成登录和进房准备，再通过 GNS UDP 连接房间宿主。每个房间有独立的权威 tick，C++ simulation 接受经过验证的数据并返回本次模拟结果。PostgreSQL 保存跨重启的数据。

React 运营台是独立的 `admin/` 项目，通过 Go 提供的管理 HTTP API 工作。后端校验每项管理权限，记录操作者、目标、结果和时间。前台接口和运营接口使用各自的授权范围。

## 数据与生命周期

- `AccountID` 持久标识登录身份。`CharacterID` 持久标识角色实例。`ActorID` 在一个房间 `epoch` 内标识模拟实体。
- 房间目录记录玩法、可见性、容量、状态和宿主公开地址。每个房间实例只有一个宿主可以写入运行状态。
- 有效座位数包含连接中、重连保留和进房预留。预留由房间串行处理。整队预留要么全部成功，要么原有状态保持一致。UDP 连接使用一次性入房票据。掉线使用房间内重连令牌。主动离房立即释放席位。
- 房间在内存里每 tick 运算，普通移动无需访问 PostgreSQL。进房前从 PostgreSQL 读取角色初值，定期在 tick 之外保存角色位置。对外发布胜利前，演练模式等待 PostgreSQL 提交奖励意图，林地探索等待本节点日志持久接收个人掉落意图。角色存档校验版本，重要经济操作按唯一业务 ID 在事务里提交。战斗录制按相同规则验证整局过程，角色存档按业务定义恢复。
- 玩法注册决定规则工厂、角色初值适配和可见性。房间目录提供目标宿主，切换房间走离房与预留入房流程。

## 验收清单

- [x] PostgreSQL 账号、会话刷新与登出、角色列表和版本化存档的存储层
- [x] 账号、会话和角色 HTTP API
- [x] 房间列表、创建、加入、关闭、整队席位预留、主动离开和断线恢复
- [x] Godot 账号大厅、登录选角、创建或加入同一 UDP 房间、掉线重连和主动离开
- [x] Godot 组队、队伍匹配和整队入房
- [x] 队伍邀请和在线状态、单人及队伍排队与取消
- [x] 背包、交易、权威战斗奖励、待发奖励的重启恢复和重复请求测试
- [x] 好友、屏蔽、聊天和可重试通知
- [x] 排行榜、赛季和分页查询
- [x] React 运营台构建及代理联调、管理权限、审计、健康检查、指标和停服排空
- [x] 玩法注册、按玩家裁剪状态、跨进程房间路由及八人容量测试

## 对照 Colyseus 与 Nakama 的补齐验收

- [x] PostgreSQL 角色基础属性与地图位置接入 C++，权威位置写回并跨宿主重登恢复
- [x] 八人实际地图和多 NPC，视野变化、弱网与命中历史验证
- [x] 空闲房回收、跨节点创建与匹配故障恢复
- [x] 公网配置下的 GNS 双向认证与部署步骤。本地双节点验证签名入房、续证重连和拒绝错误对端，并通过本地 HTTPS 签发测试。
- [x] PostgreSQL 备份恢复演练。恢复后的角色存档、余额、流水、奖励收据与迁移记录和源库一致，脚本拒绝损坏文件和已存在的目标库。
- [x] Godot 大厅与在线房间提供好友、聊天、未读通知、背包、交易和排行榜。真实账号与 UDP 场景验收通过。
- [x] 运营角色存档、资产流水、战斗收据及幂等补发。双节点测试检查同一工单只生成一份审计和收据，Chromium 验证丢失响应后可用原工单重试。
- [x] 账号邮件找回与匹配条件。临时收件器验证重置码过期、跨连接一次性核销和双范围会话撤销。匹配支持区服、开局人数和角色等级差。
- [x] 林地探索闭环。配置地图阻挡，击倒守卫贡献者各有个人掉落，拾取事务保存物品与经验。传送进石室和返回林地保留角色一席位约束。

## PostgreSQL 测试

在仓库根目录运行下列命令。脚本通过 Docker 启动临时 PostgreSQL 17 实例，使用动态回环端口，结束时清理测试实例。Astra 和平台的通用回归共用一个测试库。完整迁移及按需装配分别使用各自的空库。示例模块关闭 Go workspace。默认完整验收要求三种节点角色、组件依赖、完整安装及各组选装用例均实际通过。传给 `--` 的 Go 参数可定向运行 Astra 和平台用例，示例仍执行整套空库验收。Docker 已直接加入 PATH 时可以省去 `--wsl-distro Ubuntu-24.04`。[独立装配验收](MODULES.md#验收)

```powershell
python -u ./server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04
python -u ./server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --cluster
```

Go 回归覆盖宿主租约唯一性、过期回收，以及跨宿主竞争同一角色席位。`--cluster` 额外启动两个 Go 进程，使用 C# SDK 验证查房、预留、组队匹配、运营指标、排空和探针，以及同房间 UDP 重连、战斗、离开和奖励查询。`--client` 可单独启用 Go 回归中的 C# SDK 联测。联测从 `server/out/bridge/Release/astra_native.dll` 读取已构建的原生库，也可通过 `--native` 指定它的路径。[Windows 构建](README.md#windows-x64-构建)

双进程联测通过临时回环 TCP 代理断开观察宿主现有的 PostgreSQL 连接，验证观察宿主返回 `503`，另一宿主继续提交房间列表与在线状态变更。恢复后，原大厅和在线 SSE 连接重新获得当前投影，新连接获得当前基线，已取消的订阅释放连接槽，取消关注的账号保持移除。该用例记录断连和追平耗时。[断连验收代码](../../server/scripts/postgres_live_recovery.py)

把 `--godot` 和本机 Godot .NET 控制台程序的路径传给同一个测试脚本，可同时运行 Godot 大厅、好友、通知、交易、排行榜和实际 UDP 入场验收。

## 备份与恢复

避开数据库结构迁移安排备份。脚本使用 PostgreSQL 的 `pg_dump` 导出一致快照，生成 PostgreSQL 自定义格式归档和配套 SHA-256 校验文件。准备 Python 3.11 或以上版本，将 `pg_dump`、`pg_restore` 和 `psql` 加入 PATH，或使用 `--pg-bin` 指定工具目录。示例使用 libpq 服务条目，可用 `--service-file` 指定服务文件。也可提供受当前运维账号保护的 `--passfile`，搭配 `--host` 和 `--user`，需要时指定 `--port`。[备份脚本](../../server/scripts/postgresql_backup.py)

```powershell
python ./server/scripts/postgresql_backup.py --service astra-backup backup astra D:/backups/astra.dump
python ./server/scripts/postgresql_backup.py --service astra-restore restore astra_restored D:/backups/astra.dump
```

恢复先校验归档，再创建一个新的 UTF-8 数据库，并在一个事务中导入。恢复账号需要建库及在新库中建表和写入的权限。恢复沿用目标侧的账号，导入后按当前环境设置应用角色的授权。导入失败时可能留下空的目标库，可用另一个新库名重试。归档包含账号与存档数据，和校验文件一起存入受控目录。

正式切流前排空宿主、停写原库，检查恢复点的旧会话、重置票据和过期房间目录。确认数据和应用权限后，在启动 JSON 中更新 `database`。运行 `python -u ./server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --backup` 可在临时实例恢复并核对角色存档与经济数据，回归归档损坏和已存在目标库的处理。

## 运行持久化后端

单机容器部署可由 Compose 统一启动 PostgreSQL、迁移任务和 Astra 宿主。[Docker Compose 部署](DOCKER.md)

创建专用 PostgreSQL 数据库，在 `server/configs/config.local.json` 的 `database` 中填写连接地址、端口、数据库名、账号和密码，也可填单独的 `database.dsn`。先用有迁移权限的账号初始化，再用可读写游戏表及所需序列的账号启动服务。以下命令在 `server` 目录执行。[启动配置](CONFIGURATION.md)

```powershell
go run ./cmd/astra migrate
go run ./cmd/astra serve
```

Linux 在构建后从 `server` 目录执行以下命令。宿主自动加载同目录的原生库。显式指定私有配置文件可用于从其他目录启动。[Linux 构建](README.md#linux-构建)

```sh
astra="./out/linux-$(go env GOHOSTARCH)/astra"
"$astra" migrate -config configs/config.local.json
"$astra" serve -config configs/config.local.json
```

默认 HTTP 为 `127.0.0.1:7080`，UDP 为 `127.0.0.1:7000`。公网 HTTP 由受信任的反向代理或 `-tls-cert` 与 `-tls-key` 提供 HTTPS。`-public-api` 和 `-public-udp` 用于声明客户端实际访问的地址。`-direct-ip` 用于受信任的局域网。正式 UDP 部署需要与客户端采用同一对端认证配置。

### 公网部署

先在私有目录为各宿主生成 Ed25519 签发密钥。以下 Windows 示例在构建依赖与原生库后，生成 Go 程序并把原生 DLL 放在它旁边。Linux 使用对应架构的 `out/linux-<架构>/astra` 和 Linux 的绝对路径。命令中的地址和证书路径需替换为实际值。[Windows 构建](README.md#windows-x64-构建)

```powershell
go build -o out/release/astra.exe ./cmd/astra
Copy-Item out/bridge/Release/astra_native.dll out/release/
./out/release/astra.exe udp-keygen -out C:/astra/secrets/forest-1.pem
./out/release/astra.exe migrate
./out/release/astra.exe serve -node forest-1 -cluster `
  -http 0.0.0.0:7443 -udp 0.0.0.0:7000 `
  -public-api https://forest-1.example.com:7443 -public-udp 203.0.113.10:7000 `
  -tls-cert C:/astra/certs/fullchain.pem -tls-key C:/astra/certs/privkey.pem `
  -udp-ca C:/astra/secrets/forest-1.pem
```

对外提供 HTTPS TCP 端口和游戏 UDP 端口。多节点运行时使用同一个 PostgreSQL 和集群共享密钥，每个节点使用唯一的 `-node`，并可通过公布的 HTTPS 源互相转发请求。单节点可省去 `-cluster`。有 HTTPS 反向代理时，可将 `-http` 绑定到回环地址，由代理提供公布的 HTTPS 源。运营台使用独立的 React 静态部署。停服时先在运营台排空节点，给房间留出写回与结算时间。

使用 `-udp-ca` 启用严格 GNS 模式。房间回传 `node.udp_identity`，客户端向 `POST /v1/network/udp-certificate?node=<id>` 提交原生库生成的公钥请求。目标宿主根据已登录账号签发 15 分钟的证书，并返回本宿主的公开签发证书。客户端验证对端的签名和宿主身份后发送现有 Protobuf v1 入房票据。宿主证书每小时续期，客户端在需要重连且证书即将到期时续期。HTTPS 证书与 GNS 签发密钥分别配置。[GNS 证书接口](https://github.com/ValveSoftware/GameNetworkingSockets/blob/fb56c96a24aaf389cd712fbdcae6a3b7e5279987/include/steam/isteamnetworkingsockets.h)

从仓库根目录运行以下验收，可启动临时 PostgreSQL、双 Go 宿主，并在严格模式下运行 Godot 场景，同时测试备份恢复。提供 `--tls-openssl` 可以额外用临时证书验证 HTTPS 信任、登录签发和原生证书安装。

```powershell
python -u ./server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --cluster --certified --backup `
  --godot C:/path/to/Godot_v4.7.2-stable_mono_win64_console.exe `
  --tls-openssl C:/path/to/openssl.exe
```

验收使用 Windows x64 回环网络和独立临时数据库。生产部署后可从外部网络通过账号大厅验证公开 HTTPS、UDP 地址和断线重连，再用同库的运营台检查席位与 tick 指标。

### 账号、角色和入房

用户名注册、试玩开通与邮箱所有权验证见[玩家账号与邮箱](ACCOUNTS.md)。

HTTP 使用 `/v1`。客户端注册 `POST /v1/accounts`，用用户名和密码调用 `POST /v1/sessions` 登录，再以 `Authorization: Bearer <access_token>` 调用角色和入场接口。注册时初始化主角和个人世界。用 `GET /v1/player-save` 获取存档摘要，用 `GET /v1/characters` 读取已拥有的角色。HTTP 可用性检查使用 `/healthz` 和 `/readyz`。持久化格式见 [数据协议](DATA.md)。

Astra 的个人世界通过存档和访问权取票。用 `GET /v1/activities` 查询活动及其单人和联机选项，向 `POST /v1/activities/{activity}/enter` 提交 `play: "solo"` 或 `play: "multiplayer"`，后者可附 `party_id`。单人响应带 `grant`，联机响应带 `match`，后续通过现有匹配状态查询和确认入口拿到入场票。玩家不需要提交目标房间标识。[世界和活动规则](../gameplay/WORLDS_AND_MAPS.md#进入世界与玩法)

平台提供 `GET /v1/rooms` 查询房间。`POST /v1/rooms`、`POST /v1/rooms/{room}/reservations` 和直接加入接口在 Astra 只对明确开启直接入口的特殊模式开放。入场票包含 UDP 地址、房间 ID 和 Base64URL 票据。UDP `Join.ticket` 使用解码后的原始字节。主动离房通过 `DELETE /v1/rooms/{room}/members/{character}`，断线沿用 UDP 重连凭证。

房主可通过 `PATCH /v1/rooms/{room}/listing` 修改大厅目录，也可由运营调用 `PATCH /v1/admin/rooms/{room}/listing`。提交 `labels` 会替换标签，空对象会清空标签。可单独提交 `unlisted` 来改变发现范围。只接受模式声明的标签。更新由当前权威宿主处理，提交后其他节点的筛选使用新目录。重新提交原建房请求仍返回原房间的当前视图。

`PATCH /v1/rooms/{room}/admission` 和运营对应入口可分别设置 `accepting`、`capacity` 和 `reservation_seconds`。容量上限取自开房时的模式配置，票据期限默认 20 秒，可设 1 至 120 秒。降容会停止新预留，已占席位和此前签发的未过期票据仍可使用。提高容量后，手动关闭的房间仍须显式开启。新期限用于后续新发的票据。

运营可用 `PATCH /v1/admin/rooms/{room}/policy` 一起修改准入与目录。请求包含 `admission` 和 `listing` 两个对象，各需至少一个修改字段，需同时具有 `rooms.admission` 和 `rooms.listing`。例如 `{"admission":{"capacity":6,"accepting":false},"listing":{"unlisted":true}}`。只修改其中一类设置时也可用各自的接口。

组合关闭新准入和公开展示时，已有席位继续游玩和续接，未过期的旧票仍可兑现。目录隐藏只影响发现范围。房主邀请和访问个人世界的权限由玩法在发票时确定。[个人世界与访客设计](PLAYER_WORLDS.md#开放访问与结束招募)

运营修改房间设置时须带 `Idempotency-Key`，长度 1 至 96 个有效键字符。响应包括 `operation_id`、`request_key`、`room_id`、`kind`、`status`、以十进制字符串表示的 `revision`，以及已完成时的 `room`。修订号在同一房间的同一权威宿主代次内递增。同一运营账号用相同键和内容重试会返回原结果，改用同一个键提交不同内容会返回 409。

`GET /v1/admin/rooms/{room}/control-operations/{key}` 可在任意宿主查询自己提交的操作，需要 `rooms.read` 和该操作的修改权限。状态为 `pending`、`applied`、`cancelled` 或 `stale`。目录策略、完成回执和审计先在同一 PostgreSQL 事务提交，随后由房间循环应用准入，再同步更新本机的标签与可见性。抢占新席位和检查房间设置通过同一个房间锁协调，提交中仍可推进模拟并使用已发票据。发生提交失败时旧设置继续使用。提交结果不确定时，宿主根据数据库回执恢复本机设置，再处理新的准入或修改。

回执仍为 `pending` 时，原操作者可用相同键与内容继续提交。`GET /v1/admin/rooms/{room}/pending-control` 允许有 `rooms.resolve`、`rooms.read` 和该操作修改权限的管理员查看当前权威宿主尚待处理的请求、原提交者、提交前设置及已校验的变更字段。无待处理项时返回 `{"operation":null}`。原操作者失权后，可在 `POST /v1/admin/rooms/{room}/control-operations/{operation}/resolution` 填写 `action` 为 `apply` 或 `cancel`，并注明 `reason`。应用使用原来的修订和请求内容，取消不会改动房间策略。审计记录原提交者、实际处置者、请求和原因。完成后重复同一处置返回原回执，改为相反处置会返回 409。权威失效后该代次的待处理操作成为 `stale`。[双宿主、提交故障及运营接手验收](../../server/platform/backend/operator_room_controls_postgres_test.go)

`POST /v1/rooms/join-or-create` 接受 `character_id`、`mode`、可选 `labels`、可选 `region` 和用于新建房间的 `name`，返回普通入房票据。C# SDK 提供 `JoinOrCreateAsync`。先检查角色已有的预留，再按目录寻找匹配公开房。同地区的候选排在前面，其次尝试其他地区。`gameplay.prefer_filled_rooms` 可给指定玩法开启优先填充，宿主先查已占席更多且还有位的房。目录占用用于排序，实际空位、标签和准入由宿主确认。确实找不到可用房时才创建，并将同一个地区偏好交给新房分配器。发票响应超时后重试先检查已提交的席位。[目录规模验收](LOAD_PROFILE.md#房间目录规模验收)

`POST /v1/rooms/join` 接受 `character_id`、`mode`、可选 `labels` 和可选 `region`。它按同一策略寻找已存在且接受新席位的公开顶层房间，包括公开的持久房。候选宿主须公布相同的玩法发布指纹。远端宿主在发票前再次核对指纹，明确拒绝不兼容的查找请求后可以继续试下一个候选。发票结果未知时，重试先查角色的持久席位。无合格房间时返回 `404 not_found`。角色重试可取回尚有效的原票，即使改变了地区偏好。C# SDK 提供 `JoinExistingAsync`。[混版与跨宿主验收](../../server/platform/backend/room_join_postgres_test.go)

`POST /v1/rooms/lookup` 接受形如 `{"ids":["room-a","room-b"]}` 的对象，单次可提交 1 至 256 个 ID。返回房间数组，按每个 ID 第一次出现的顺序去重。可查看公开顶层房和账号自己创建的隐藏顶层房。过期、删除、其他账号的隐藏房及子房均忽略。C# SDK 提供 `LookupRoomsAsync`。[跨宿主验收](../../server/platform/backend/room_lookup_postgres_test.go)

`GET /v1/rooms/page` 按游标浏览同一可见范围，支持 `mode`、`label.<key>`、`min_seats` 和 1 至 256 的 `limit`。`sort=id` 按房间 ID 排序，省略时也是这个顺序。`sort=name` 按名称和房间 ID 排序，同名房间也能连续翻页。首请求省略 `after`，后续把返回的 `next` 作为 `after`，直至响应省略 `next`。游标绑定账号和筛选条件，更换条件时应从第一页开始。每页读取最新的可见目录。C# SDK 提供 `SearchRoomPageAsync`。[跨宿主游标验收](../../server/platform/backend/room_search_page_postgres_test.go)

`GET /v1/rooms/live` 可用房间列表的筛选和分页参数订阅公开房。新连接先收 `rooms_snapshot`，再按顺序收含新增或变更房间、移除 ID 的 `rooms_patch`。排序变化时补发 `order`。服务端可用新的快照替换落后订阅的视图，改筛选或重连也会收到新快照。平台按筛选条件合并查询。一个玩法的目录变化只唤醒该玩法与订阅全部玩法的目录，私人世界的占用变化不唤醒公开目录。宿主变化和定期核对处理租约失效及遗漏的通知。可用 `astra_room_lobby_queries_total` 观测大厅读取 PostgreSQL 的次数。[目录验收](LOAD_PROFILE.md#房间目录规模验收)

C# SDK 的 `WatchPublicRoomsAsync` 会把补丁合并为当前列表。Godot 公共大厅使用这条推送，断开后重连以获取新的基线。个人世界通过各自的授权列表进入。客户端同时订阅账号通知时，可给 `GET /v1/live` 加 `rooms=false`，使该连接只接收选定的账号事件。

`GET /v1/rooms?public_only=true` 与 C# SDK 的 `SearchPublicRoomsAsync` 使用大厅的公开可见范围，即使调用者恰好是某个隐藏房的房主。集群可给公开列表首屏和 `GET /v1/rooms/live` 启用 Redis 页缓存。PostgreSQL 的目录修订决定查询读取哪个页面。缓存还按宿主租约提前到期，缺失、校验失败或 Redis 断开时从 PostgreSQL 查并按需重建。带偏移的搜索、当前游标接口、房主可见列表、候选宿主、票据和席位各走现有的权威查询。[Redis 设置](CONFIGURATION.md#redis-跨宿主通知)

### 邮箱找回

在接收账号请求的节点启动配置中启用 `smtp.enabled`，设置 `smtp.address` 与 `smtp.from`。使用有认证的邮件中继时同时配置 `smtp.user` 和 `smtp.password`。邮件中继需要支持 STARTTLS，证书须受系统信任。两个客户端的登录界面都有「找回密码」。

`POST /v1/accounts/password-reset/requests` 接受 `username` 并返回通用受理响应。只有账号已验证当前找回邮箱时才异步发邮件，同账号发码有一分钟间隔。将邮件里的重置码与新密码提交到 `POST /v1/accounts/password-reset`。重置码 20 分钟有效，改密成功会撤销账号已有的游戏和运营 HTTP 会话。已经建立的 UDP 房间席位按房间生命周期回收。邮件发送开启前，找回请求会显示当前服务未开启。验收使用临时收件器，实际邮件由部署方配置的中继投递。

### 匹配、经济与社交

队伍和邀请保存在 PostgreSQL。客户端用 `POST /v1/presence` 续期在线状态，未续期的会话在 45 秒后离线。队长可通过 `POST /v1/matchmaking` 提交已选角色、在线且准备好的整队。给出 `room_id` 时整队预留指定房间，留空时按玩法等候玩家或其他队伍。可选 `region` 将队伍匹配到同地区组，`max_level_gap` 限制组内最高和最低角色存档等级之差。设置 `min_players` 后，在至少等待八秒且已到所选人数时可开局。队员各自通过 `GET /v1/matchmaking/current` 取自己的票据。排队阶段可取消，匹配成功后按普通房间规则离开。

`DELETE /v1/matchmaking/tickets/{ticket}` 只取消请求账号当前持有的指定排队票，旧请求无法取消后来提交的新票。队长可通过 `PATCH /v1/parties/{party}/leader` 传 `account_id` 移交队长，也可删除 `/v1/parties/{party}/members/{account}` 中的其他成员，或删除队伍本身。队伍变动与撤销其排队票一并提交。正在分配席位的队伍会收到忙碌响应，解散后原邀请失效。

队伍也可以公开招募。目录支持按标签、加入方式和剩余席位过滤，队长可选择允许直接加入或逐个审批。[队伍与匹配](PARTIES.md)

匹配器按入队时间优先为最早能开局的队伍找人。它会跳过人数凑不齐或条件不符的票，队伍始终整队进入。比如八人房按顺序来了四人、一人、四人，两支四人队立即开局，单人的票保留原排队时间。允许提前开局时，以最早入选票的等待时间计算八秒，并检查每张入选票的最低开局人数。整个房间须满足其中最严格的等级差，每两张票都须通过彼此的数值条件。

玩法可以注册候选比较和组就绪回调，为自动匹配增加规则并决定房间计划。[Go 匹配扩展](MATCHMAKING.md)

只按人数凑队时，匹配器能查出剩余席位的可行组合。叠加数值、等级等限制后，每轮对每个目标人数限制尝试次数，等待中的票会在之后的扫描中轮换候选顺序。复杂条件可能需要多轮。多宿主目前共用一把 PostgreSQL 会话级匹配锁。[匹配与房间验收](../network/QUALITY.md#八人探索与可见字段容量)

#### 战斗结算与交易

演武场根据 C++ 的权威击倒事件结算整场胜利。房间 ID、`epoch` 与结算 tick 组成结果 ID。同一 tick 中重复报告同一演练敌人的击倒，所有已入场角色共享一条待发记录。房间在写入录像、推进可查询状态和角色检查点、回应动作或发送胜利事件前，通过 `RoomOptions.CommitEvents` 等待 PostgreSQL 提交奖励意图。

演武场等待数据库往返的期限取自 `host.reward_commit_timeout`。写入失败时房间结束，最后公开的状态停在此前已提交的 tick。若入库后、发送胜利或实际发奖前宿主退出，任何连接同一数据库的宿主都可以继续发放，收据和角色资产在同一个事务提交。相同结果可安全重试，内容冲突会报告错误。客户端通过角色的 `/inventory`、`/rewards` 查看已到账的金币和道具。

结果登记保留原始内容的摘要。计入排位的有效结果将胜场、赛事成绩、奖励和回执一起提交。钱包或背包到上限时，这笔结算回滚，原意图留在队列等候重试。跨宿主使用同一结果 ID，整笔结算只提交一次。[故障回归](../../server/platform/backend/reward_settlement_postgres_test.go)

##### 奖励投递诊断

运营凭 `rewards.read` 调用 `GET /v1/admin/reward-deliveries` 或 `GET /v1/admin/reward-deliveries/{id}` 查未交付任务。列表可按玩法 `mode` 和状态 `state` 筛选，以 `next` 续页。单笔显示结果 ID、来源房间或赛事、计分是否已提交、尝试次数、最近尝试时间及下次时间。冠军奖的投递键为 `championship.<赛事ID>`。故障代码区分资产容量、无法验证的原始意图、结果冲突、找不到收件角色和交付失败。任务详情使用摘要字段，故障原文保留在服务端日志。

宿主领取任务后立即推迟再次领取时间，处理较慢时其他宿主可继续领取其他任务。资产容量会自动重试，内容校验失败的任务暂停领取。管理员可用 `rewards.retry` 向 `POST /v1/admin/reward-deliveries/{id}/retry` 传入 `{"reason":"已核对容量"}` 和 `Idempotency-Key`，令后台尽快重试原意图。动作与审计同事务提交。使用原请求键重试返回同一处置回执，即使该笔奖励已经送达。重试仍执行原内容校验。 [双宿主运营回归](../../server/platform/backend/operator_reward_delivery_postgres_test.go)

林地在同一回调中把该 tick 的个人掉落意图交给本节点日志持久接收，随后即可公开击倒、继续推进模拟。后台合并已就绪的同类意图，PostgreSQL 提交后玩家才查得到个人掉落。恢复未入库的结果需保留原节点标识和日志卷，入库后的掉落由 PostgreSQL 保存。[框架与玩法的责任](SCHEDULING.md) · [写入阻塞与强制重启验收](LOAD_PROFILE.md#个人掉落写入阻塞时的双人联机验收)

`python -u ./server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 -- ./game` 覆盖两个角色的胜利发布。测试在房间交付首个胜利数据包时强制结束生产进程，再通过独立的数据库连接恢复，核对待发意图与两名角色各自的最终余额。

交易使用角色的 `/trades` 发起报价，目标角色所属账号可接受，发起者可取消。报价请求需要 `Idempotency-Key`。接受交易在同一事务里转移道具和金币。

好友、申请、推荐和屏蔽使用 `/v1/social`。[社交查询与批量操作](SOCIAL.md)

聊天按私聊、队伍、房间、公会和全局频道授权。消息通过 `Idempotency-Key` 去重。`GET /v1/chat/{scope}/{channel}` 返回按消息 ID 升序排列的 `messages`、可向旧历史翻页的 `older` 和可保存做续读的 `newer` 游标。默认取最新 50 条，`limit` 可设为 1 至 100。传 `before=<older>` 向旧消息翻页，传 `after=<newer>` 依次补读新消息。游标限定同一频道，空页也会给出可继续轮询的 `newer`。

作者用 `PATCH /v1/chat/{scope}/{channel}/{message}` 提交 `body` 编辑仍可访问频道内的消息，或用 `DELETE` 撤回。编辑保留原消息 ID，响应包含 `edited_at`。频道订阅者会收到更新提示并重新读取当前页。旧页也可以重新读取，`after` 游标仍只补读新消息。重试原发送请求时会得到当前内容，已撤回的消息返回 404。

### 运营聊天审核

`GET /v1/admin/chat?scope=&channel=&sender_id=&before=&after=&limit=50` 需要 `chat.read`。消息按 ID 倒序。默认显示全局、房间、队伍及公会消息，可用 `scope`、`channel`、`sender_id` 缩小范围。读取私聊需要 `chat.private`，并指定 `scope=direct` 和按字典序拼接的 `channel=账号A/账号B`。运营接口中的消息 ID 为十进制字符串。

`older` 和 `newer` 分别用于下一次请求的 `before` 和 `after`，两者每次只传一个。游标绑定原频道和发送账号。游标所在消息被撤回后仍可翻页。每页按当时的数据库快照读取，查看刚到的消息时可刷新最新页。

`POST /v1/admin/chat/removals` 需要 `chat.delete`，提交 `scope`、`channel`、`reason` 和 `Idempotency-Key` 请求头。正文可填 1 至 100 个 `ids`，或同时填 RFC 3339 的 `from`、`before`。按时间清理需 `chat.purge`，范围包含起始时刻，截止时刻排除。私聊撤回同时需要 `chat.private`。任一指定 ID 属于其他频道或不存在时，整个请求返回 404。

响应 `removed` 是本次实际撤回数量。按时间清理每次最多撤回 100 条，`more` 为真时可确认后用新请求键执行下一批。同一运营账号用同一个请求键和内容重试时返回原收据，换内容返回 409。消息撤回、收据和审计同事务提交，订阅玩家收到更新提示。具有 `audit.read` 的人员可查看撤回原因、频道标识和操作范围，私聊的审计频道标识含参与账号 ID。消息正文仅在聊天历史中按权限读取。[权限模板](OPERATOR_ACCESS.md) · [运营实现](../../server/platform/backend/operator_chat_removals.go)

通知与触发它的写入共用事务，由收件人读取并确认。`DELETE /v1/social/notifications` 接受 `{"ids":[…]}`，最多 100 项，只隐藏当前收件人的指定通知。重复删除与源事件重试均保持同一结果。

### 运营公告与玩家通知

运营台「公告」可向一个账号或发布时已创建的全部账号写入持久收件箱。标题最多 100 字符，正文最多 2,000 字符。在线玩家收到现有 SSE 通知后刷新收件箱，离线玩家登录后可读。Godot 在「通知」里显示公告标题，选中后显示纯文本正文。公告沿用通知的数据封套 `{"format_version":1,"data":{"announcement_id":"1","title":"…","body":"…"}}`。

发布请求用 `Idempotency-Key` 查重。相同发布者和相同内容复用原公告，内容改变时返回 409。发布和审计同事务提交。后台宿主每次最多为 128 个账号写入收件箱。在同一事务中写入通知、推进游标并更新实时订阅修订，其他宿主可接着处理。队列区分待投递、投递中和完成。页面上的投递数表示成功写入收件箱的数量。

| 运营路径 | 权限与操作 |
| --- | --- |
| `GET /v1/admin/announcements`、`GET /v1/admin/announcements/{id}` | `announcements.read`。按公告编号翻页或读取单条状态。列表可带 `before` 和 `limit`。 |
| `POST /v1/admin/announcements` | `announcements.send`。提交 `audience`（`account` 或 `all`）、`title`、`body`。定向发布填写 `account_id`。 |
| `GET /v1/admin/notifications`、`GET /v1/admin/notifications/{id}` | `notifications.read`。列表可按 `account_id` 查收件人，用 `before` 和 `limit` 翻页。详情可查已撤回的通知。 |
| `DELETE /v1/admin/notifications/{id}` | `notifications.delete`。提供 1 至 160 字符的 `reason`，从指定玩家收件箱隐藏这条通知，并唤醒在线客户端。 |
| `POST /v1/admin/notifications/online` | `notifications.send_online`。提交 `audience`（`accounts` 或 `all`）、`title`、`body`、`reason` 及 `Idempotency-Key`。定向时填 1 至 64 个不同的 `account_ids`。返回 `queued_feeds`。 |

运营角色默认可读，管理员可发布和撤回。运营接口中的公告和通知编号用十进制字符串。撤回保留原事件键，重复请求和源事件重试不会重新显示通知。发布审计记录操作者和受众，撤回审计记录操作者、收件账号和原因，正文留在通知详情。付款、奖励、队伍等原事件继续由各自系统负责。[双宿主验收](../../server/scripts/postgres_announcement_checks.py) · [运营台](../admin/README.md)

在线通知只投递给请求捕获的活跃订阅。`queued_feeds` 表示当前进入短期队列的连接数。同账号的多个订阅分别计数。客户端订阅在线投递后会收到 `operator_notice`，数据含 `format_version: 1` 与 `data.title`、`data.body`。标题最多 100 个字符，正文最多 1,000 个字符，规范化后的消息数据上限为 4 KiB。连接断开或短期队列过期后，客户端通过收件箱查不到这条临时通知。

同一操作者用同键重试相同内容会得到原连接数，换发送对象或内容并复用旧键返回 409。收件账号的排序不影响请求身份。入队、请求回执和审计在同一事务提交。审计记录原因、受众范围与目标数，标题、正文及目标账号列表只用于此次投递。[双宿主验收](../../server/platform/backend/operator_notification_online_postgres_test.go)

### 批量业务通知与在线投递

收件箱服务负责通知数据和回执。玩法、好友和公会的单条通知使用 `inbox.NotifyTx` 与触发该通知的业务一同提交。Redis 转发收件箱修订，接收宿主从 PostgreSQL 读取已提交的数据。公告服务维护自己的投递批次及进度。在线通知由后端根据当前登录和订阅状态调度。[收件箱服务](../../server/platform/services/community/inbox) · [Redis 双宿主验收](../../server/platform/backend/notification_redis_postgres_test.go)

受信 Go 模块可调用 `store.Inbox.SendBatch`，一次向多个账号写入最多 64 条持久通知。单条 JSON 对象不超过 4 KiB，整批内容和标识合计不超过 64 KiB。来源和请求键标识批次。接收者、项目键及 JSON 内容经规范化后相同的重试返回原条数，内容变化返回冲突。批次回执、收件箱和 SSE 修订同事务提交。玩家可在收件箱按正常规则补读。 [持久批次实现](../../server/platform/services/community/inbox/batches.go)

`Store.SendOnlineNotifications` 按指定账号即时投递，`Store.BroadcastOnlineNotification` 向调用时捕获的活跃订阅广播一条消息。广播最多覆盖 4,096 个活跃订阅，超过上限时拒绝整个广播。排队前会再次检查当前游戏会话。返回值表示已入队的订阅数。每账号最多三个在线通知订阅，每条订阅最多排八批，超过时移除最早批次，未交付的批次十秒后过期。正常关闭连接会清理队列。宿主意外退出时，未交付的短期队列仍会按时过期，订阅租约最长 30 秒。新连接使用独立订阅标识。临时消息只从活跃订阅读取。 [在线投递实现](../../server/platform/backend/notification_online.go)

客户端用 C# `BackendClient.LiveEventsAsync(onlineNotifications: true)` 订阅同一条 `/v1/live`，同时接收状态变更提示和每批 `online_notifications` 载荷。启用 Redis 时由它唤醒其他宿主，断开时用 PostgreSQL 轮询在保留期内继续取短期队列。 [C# 与数据库回归](../../server/platform/backend/notification_sdk_postgres_test.go) · [Redis 回归](../../server/platform/backend/notification_redis_postgres_test.go)

#### 受信通知维护

受信 Go 调用方使用 `inbox.Ref{AccountID, ID}` 指定每条通知的接收者和编号。调用方负责授权。 `store.Inbox.Lookup` 每次最多查询 100 条，按数字 ID 升序返回仍可见的指定通知。 `store.Inbox.DeleteByID` 最多批量隐藏 100 条，返回实际隐藏数量。接收者不匹配、通知缺失或已隐藏时跳过。删除保留原投递键和已读时间，原投递重试仍沿用原回执。

`store.Inbox.Correct` 每次可替换最多 64 条业务通知的 `data` 对象，沿用业务发送的 4 KiB 单条和 64 KiB 整批上限。任一条不匹配、已隐藏或不可修改时整批撤回。业务通知保留接收者、ID、种类、数据版本、投递键、创建时间和已读时间。原生通知由各业务系统维护结构化内容与归属。多条修改提交后，每个有变更的收件箱更新一次 SSE 修订，提交内容与当前值相同时返回零条变更。现有玩家读删和运营撤回权限继续适用。[维护实现](../../server/platform/services/community/inbox/maintenance.go) · [真实双宿主回归](../../server/platform/backend/notification_maintenance_postgres_test.go)

赛季和总榜使用 `/v1/leaderboards/{mode}`。每个角色的名次按胜场降序和角色 ID 排序，翻页使用 `next_cursor`。`GET /v1/leaderboards/{mode}/around/{character}` 返回该角色的绝对名次与附近成绩。可选 `season` 和 `limit`，默认返回 11 条，最多 100 条。临近榜单边缘时从另一侧补齐，角色无成绩时返回 404。玩法也可以使用独立的积分或竞速榜。[通用分数榜](LEADERBOARDS.md)

## 运营

从独立的 React 运营台登录，查看房间席位、tick 耗时和输入丢弃情况。版主可以管理账号封禁、踢出席位和移除聊天消息。运营可以管理房间准入、创建赛季、查看审计和排空节点。管理员还可以修改权限。使用管理员或运营账号的有效运营访问令牌可以访问 Prometheus 文本指标 `GET /metrics`。使用 `POST /v1/admin/node/drain` 停止该节点创建房间和接受新席位。停止进程时，`-drain` 给现有房间留出收尾时间，退出前重试已排队的奖励。部署说明见 [运营台 README](../admin/README.md)。

### 运行指标

Prometheus 可使用启动配置中的专用令牌抓取本进程，运营会话可以按权限查询指定宿主。HTTP 按请求方法、注册路由模板和状态记录请求数，以固定分桶统计时延。另有请求与响应正文的字节数、正在处理的请求、HTTP 连接状态及 PostgreSQL 池占用、等待和关闭计数。正文统计按处理器读写计数，长连接在结束时写入时延。

快速加入和目录指标可以区分下列阶段。标签来自固定枚举。

| 指标 | 统计内容 |
| --- | --- |
| `astra_room_directory_phase_duration_seconds` | 候选查询、宿主探测、建房选址、PostgreSQL 席位提交、宿主发票、大厅读取和投影生成。大厅刷新结果区分有变化、无变化和跳过。 |
| `astra_room_directory_join_duration_seconds` | 两个快速加入入口在认证后处理找房和发票的总用时。 |
| `astra_room_directory_candidate_probes` | 每次候选搜索实际尝试的宿主数直方图。 |
| `astra_public_room_directory_cache_reads_total`、`astra_public_room_directory_cache_writes_total` | 公开页的 Redis 命中、未命中、不可用、写入成功和写入失败。 |

数据库不可达时，专用令牌仍可读取 HTTP、UDP、进程和 PostgreSQL 池的本机数据。`astra_metrics_database_up` 变为 `0`，依赖数据库的聚合暂时从响应中省略。数据库恢复后，聚合随下一次抓取恢复。该行为通过真实宿主的 PostgreSQL TCP 断开测试验收。[启动配置](CONFIGURATION.md#prometheus-抓取令牌) · [故障联测](../../server/scripts/postgres_live_recovery.py)

#### 业务自定义指标

可信 Go 模块可在启动期通过 `backend.ApplicationMetrics` 注册计数器、数值仪表和耗时直方图，将同一个登记表传给 `APIOptions.ApplicationMetrics`。`RegisterCounter` 返回可并发 `Add` 的计数器，`RegisterGauge` 返回可 `Set` 有限浮点值的仪表，`RegisterDurationHistogram` 接收递增的耗时分桶并返回可 `Observe` 的直方图。

每个进程最多注册 64 个指标族、128 条时间序列，每条最多四个固定标签，每个直方图最多 16 个有限分桶。标签在注册时确定，记录时只传数值。指标以 `astra_app_` 为前缀，计数器加 `_total`，耗时分布采用秒。实际的农场采收规则和探索地图目录查询分别记录到 `astra_app_operation_reads_total` 的两条序列。指标保存在宿主内存中，PostgreSQL 中断时仍由有权限的 `/metrics` 导出。[登记实现](../../server/platform/backend/application_metrics.go) · [断库回归](../../server/platform/backend/application_metrics_postgres_test.go)

### 宿主关闭钩子

受信 Go 代码可在宿主装配时传入 `hostlifecycle.Hooks`，在 `BeforeShutdown` 与 `AfterShutdown` 各登记按顺序执行的 `func(context.Context) error`。标准命令入口默认使用空列表。直接嵌入通用层的宿主可调用 `hooks.Shutdown(ctx, budget, cleanup)`，由 `cleanup` 负责核心资源回收。 [通用关闭协调](../../server/platform/core/hostlifecycle/shutdown.go) · [Astra 宿主入口](../../server/cmd/astra/main.go)

关闭前钩子可以在宿主服务仍可用时收尾。随后宿主停止新房和席位分配，保留 `host.drain` 配置的房间收尾时间，关闭 HTTP 和 GNS，等待后台任务退出并重试奖励，最终释放租约、持久效果日志和 PostgreSQL 连接。关闭后钩子在这些步骤完成后执行，访问外部服务时应使用自己管理的连接。

Astra 为关闭前和关闭后阶段各提供 1 秒。正常出错或 panic 会记录到最终错误，剩余时间内继续执行其他钩子。超时会取消该阶段的 `context`，核心清理照常执行。Go 无法强制停止忽略取消的钩子，因此钩子应响应 `context`，并把可靠的宿主资源清理放在核心关闭流程内。停机结果汇总钩子、排空与资源回收错误。 [独立宿主测试](../../server/cmd/astra/shutdown_test.go)

### 计划关闭房间

房主和运营请求关闭房间时，权威宿主为该房留出 500 毫秒或两个 tick 间隔中的较长者。宿主正常停机时，所有运行房间共用由 `host.drain` 决定的截止时间。计划启动后停止发放新席位，已发票据和持有原席的重连可在窗口内继续使用。运营的节点排空入口可以单独停止接受新房和席位。

Go 世界在首次可处理的权威 tick 从 `TickInput.Termination` 读取 `room_closed` 或 `host_shutdown`，以及按剩余时间换算的 `DeadlineTick`。世界可以继续处理常规输入并提交 `Frame.Events`，仍经已有的事件提交、状态发布和 v1 回放流程。第一次计划保留原因和期限。请求在计划受理后断开时，房间仍按原期限关闭，维护任务随后清理目录。已受理的关闭计划对其他房间不持锁等待。

截止时间之外不会开始计划中的新 tick。已进入事件提交的工作共享同一截止时间，提交结果按原事务规则处理。传输已停、权威租约失效或宽限为零时可立即结束。世界步和资源清理仍须遵守原调用契约。计划通知在仿真关闭前发生，房间插件原有的关闭前后回调用于最终资源回收。 [双宿主回归](../../server/platform/backend/room_termination_postgres_test.go) · [回放和故障回归](../../server/platform/core/netcode/room_termination_test.go)

运营权限可以从账号详情查看角色存档、各币种余额、背包、最近的战斗奖励收据和分页资产流水。管理员可通过 `POST /v1/admin/characters/{character}/grants` 补发，提交 `currencies`、可选道具和原因。每个币种或道具的发放上限为 1,000,000。请求携带 `Idempotency-Key`，同一角色的同一工单和内容返回原收据，修改内容会产生冲突。补发收据、余额、流水、成功审计和收件箱通知在同一事务提交。通知写入失败时，另一个宿主可以用原工单重试。[补发服务](../../server/platform/services/economy/assets/grants.go) · [双宿主回归](../../server/platform/backend/economy_postgres_test.go) · [钱包数据规则](DATA.md#钱包与资产流水)

### 角色资产对账

运营账号页的「账号资产流水」可以按日期查看该账号所有角色的流水。`GET /v1/admin/accounts/{account}/ledger` 使用 `characters.read`，可选 `from`、`until` 和 `limit`，时间采用 RFC 3339，包含起点并排除截止点。结果按记录时间与 ID 倒序，`entries` 包含角色、来源、收据和资产变化。传入 `after` 继续读取 `next` 所指的页，需保留账号和筛选条件。流水 ID 使用十进制字符串。每个角色使用索引读取有限候选，再合并本页。[跨宿主回归](../../server/platform/backend/operator_account_ledger_postgres_test.go)

### 资产流水附注

运营可在账号级或角色级资产流水展开一条记录的附注。读取使用 `GET /v1/admin/characters/{character}/ledger/{ledger}/annotations` 和 `characters.read`。结果包含 `annotations` 和可选 `next`，默认 32 条，每页 1–100 条。以 `after=next` 继续同一条流水，新增附注不会挤动已取得的续页边界。

写入使用同一路径的 `POST`，同时需要 `characters.read` 和 `characters.ledger.annotate`。提交 `Idempotency-Key` 及 `{"metadata":{"note":"已核对发货工单"},"reason":"处理客服反馈"}`。理由去除首尾空白后为 1–160 字符，元数据必须是有效 JSON 对象，最多 4,096 字节和 16 层容器。PostgreSQL 规范化后的文本另限 8,192 字节。响应 201 返回附注 ID、流水 ID、来源、作者、元数据和时间，两个 ID 都是十进制字符串。

受信 Go 可先用 `Store.CharacterAssetLedger(ctx, character, before)` 找到流水，再用 `Store.AppendAssetLedgerAnnotation` 和 `Store.AssetLedgerAnnotations` 写入及查询附注。角色流水最多返回 50 条，传 `before=0` 取最新页，用最后一条的 ID 继续。请求键按流水、作者类型和作者隔离，等价元数据及理由重试返回原附注，内容冲突返回 409。运营写入和成功审计原子提交，审计包含理由和 ID，备注正文保存在附注表。原流水、资产和发放收据保持不变。进入删除流程的账号停止对该接口开放，清除流水时级联清除附注。[附注服务](../../server/platform/services/economy/assets/ledger_annotations.go) · [双宿主回归](../../server/platform/backend/asset_ledger_annotations_postgres_test.go)

### 资产对账报告

用 `characters.read` 查询单个角色，或在同一只读快照查看某个账号下各角色的报告。每项差异包含 `kind`（`currency` 或 `item`）、资产键 `asset`、实际余额 `actual` 和流水合计 `expected`。金额以十进制字符串返回。金币是 `{"kind":"currency","asset":"gold"}`。

| HTTP | 用途 |
| --- | --- |
| `GET /v1/admin/accounts/{account}/reconciliation` | 返回该账号下角色的对账报告。 |
| `GET /v1/admin/characters/{character}/reconciliation` | 返回角色报告、`revision`、状态和证据异常。 |
| `POST /v1/admin/characters/{character}/reconciliation` | 以 `characters.reconcile` 提交报告的 `revision`、`reason` 及 `Idempotency-Key` 请求头，成功返回修复的余额项数。 |

报告有账实一致、存在差额和证据不足三种状态。服务端会核对仍可查的补发、奖励、购买、交易、赛事及玩法收据。农场收据支持核对流水归属、物品和增量方向，数量取自原流水。流水缺失、无效或合计越界时，保留报告供人工检查。管理员可以依据已核验的流水重建存在差额的余额，流水本身作为原始凭据保留。

修复在角色资产锁内重算报告，角色收到新奖励后，旧报告会返回 409。修改和审计在同一 PostgreSQL 事务提交，审计失败会回滚余额和请求回执。同一个请求键可跨宿主重试，审计记录原因以及修改前后的金额。[资产对账实现](../../server/platform/services/economy/assets/reconciliation.go) · [双宿主回归](../../server/platform/backend/operator_asset_reconcile_postgres_test.go) · [运营联测](../../server/scripts/postgres_operator_audits.py)

运营可分页查找账号，并按权限查看登录标识、角色和好友关系。[账号和社交权限](SOCIAL.md#运营账号和社交关系)

运营可读写 `/v1/admin/accounts/{account}/notes`。新备注用 POST 提交 `body` 与 `Idempotency-Key`。备注仍存在时，同一请求重发返回原备注。GET 按新到旧分页，DELETE `/v1/admin/accounts/{account}/notes/{note}` 删除备注内容并保留请求键，旧重试会收到冲突。返回的备注 ID 是十进制字符串。写入和删除与审计同事务提交，审计只保存备注 ID。

### 运营审计

两个入口均要求 `audit.read`。`GET /v1/admin/audit` 支持组合 `actor_id`、`action`、`target` 及 RFC 3339 时间区间 `from`、`until`。起点包含，终点排除。审计按 `id` 降序排列，`id` 以十进制字符串返回。保持筛选条件，用末条 ID 作 `before` 获取更早记录，`limit` 最多 100。

`GET /v1/admin/audit/actors?search=&after=&limit=` 查询有历史审计记录的操作者，支持按账号 ID 或当前显示名查找。返回 `actors` 及可选的 `next`，续页时沿用搜索词并把 `next` 传给 `after`。账号移除后仍可按原 ID 筛选其历史事件。运营网页可查找并选择操作者，按本地时区填写时间，保留筛选条件前后翻页及查看记录详情。[运营台](../admin/README.md) · [跨宿主回归](../../server/platform/backend/operator_audit_postgres_test.go)

### 运营二次验证

为接收运营登录的宿主配置验证器密钥后，可在 React 运营台登录页绑定验证器。运营账号填写用户名和密码，选择「绑定验证器」，把页面提供的密钥录入验证器 App，然后提交当期六位代码。开始绑定使用 `POST /v1/admin/mfa/enrollment`，提交 `identifier` 和 `password`。用返回的挑战和验证器代码提交 `POST /v1/admin/mfa/enrollment/confirm`。挑战五分钟内有效，只有最近开启的挑战可以确认。绑定时撤销该账号原有的运营会话，并返回八枚只展示一次的恢复码。[密钥配置](CONFIGURATION.md#宿主和传输) · [TOTP 标准](https://datatracker.ietf.org/doc/html/rfc6238)

`POST /v1/admin/sessions` 接收 `identifier` 和 `password`。验证器已绑定时，`code` 填六位代码或一枚恢复码。同一验证器时间步和同一恢复码都只可成功使用一次。错误尝试按账号在各宿主间累计，五分钟内累计五次后暂停接收代码。种子加密保存，恢复码使用摘要保存。登录使用相同密钥的任一宿主均可验证。已绑定或被要求绑定的账号遇到未配置密钥的节点时，运营登录返回 503。

管理员可用自己的运营会话调用 `PATCH /v1/admin/accounts/{account}/mfa`，提交 `{"required":true}` 要求权限低于自己的运营账号先绑定再登录；设置为 `false` 取消强制绑定要求，已绑定的验证器继续生效。对同一路径执行 DELETE 会删除旧绑定及恢复码，并强制重新绑定。策略变化和重置撤销目标账号的运营会话，并写入审计。管理员可自行绑定，重置接口只接受对权限较低账号的请求。

### 运营密码锁定与重置

运营登录和验证器绑定共用按账号计算的密码失败次数，各宿主通过 PostgreSQL 对齐。同一分钟的密码尝试窗口累计五次错误后，暂停用该账号密码进入运营台一分钟。密码错误统一返回 401。在锁定期提交正确密码时返回 429。正常获取运营会话或开启绑定挑战会清零密码失败次数。二次验证错误仍按自身的次数和窗口计数。既有会话、游戏登录和其他账号可以继续使用。[Nakama 登录限制](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/login_attempt_cache.go) · [NIST 验证限速参考](https://pages.nist.gov/800-63-4/sp800-63b/authenticators/#rate-limiting-throttling)

管理员可从账号页签发重置码，或用运营会话调用 `POST /v1/admin/accounts/{account}/password-reset`。目标须是权限低于管理员的运营人员。签发立即撤销目标的运营会话与未完成的验证器绑定，暂时阻止新运营登录。响应一次性显示 `code` 和 `expires_at`。码有效期为 30 分钟，重新签发会替换上一枚。失效后管理员可重签。数据库仅保存码的摘要。

账号持有人在运营登录页选择「使用管理员重置码」，或向 `POST /v1/admin/password-reset` 提交 `code` 和 `password`。兑换在同一事务内消耗码、更新共用账号密码、撤销游戏及运营会话和已有邮件重置码，并清除运营登录的密码限制。已绑定的验证器仍有效。签发与兑换分别写入审计，审计只记录账号与动作。邮箱找回可以继续用于普通账号，也可以更换运营人员的共用密码。已经签发的运营重置码仍需完成后才能登录运营台。

### 房间 tick 耗时分位数

`GET /metrics` 导出的 `astra_room_tick_duration_seconds` 记录一个宿主上所有房间每次成功推进模拟所用的实际时间，单位秒。桶上界为 0.05、0.1、0.25、0.5、1、2、4、8、12、16、20、33、50、100、250、1000 毫秒和 `+Inf`。各桶是累计计数，`_sum` 和 `_count` 分别给出总秒数与总样本数。新宿主从零开始，关房后仍保留样本。每个宿主只导出一组桶，采集时每个宿主只选一个目标。

以下 PromQL 分别估算全集群最近五分钟的 p95、p99，结果为毫秒。要定位具体宿主，可将 `sum by (le)` 改为 `sum by (instance, le)`，并用 Prometheus 的目标标签选定所需集群。

```promql
1000 * histogram_quantile(0.95, sum by (le) (rate(astra_room_tick_duration_seconds_bucket[5m])))
```

```promql
1000 * histogram_quantile(0.99, sum by (le) (rate(astra_room_tick_duration_seconds_bucket[5m])))
```

### 空间热点与区域发送压力

运营台的「房间列表 → 查看 → 空间热点」可以切换按订阅人数或实际站位排序。运营仪表盘接口 `GET /v1/admin/dashboard?node=节点ID` 在区域房间的 `rooms[].metrics.region` 提供最近一个样本。省略 `node` 查询当前宿主。首个成功 tick 产生第一份样本，此后每经过一个模拟秒更新一次。响应中的 `tick`、`window_ticks` 和 `tick_rate` 给出采样时刻和统计区间。

| 字段 | 含义 |
| --- | --- |
| `hot_cells` | 最多八个有玩家的格子，按实际人数、订阅人数降序，同分按空间 ID、X、Z 升序。X、Z 是格号。每格给出玩家数、订阅人数、常驻记录数和窗口内发生的区域事件数。订阅人数按空间和格子范围计算，具体记录还要经过所有者和玩法过滤。 |
| `subscribed_hot_cells` | 最多八个有订阅者的格子。即使无人站立，只要格内有记录，或采样窗口内发生过区域事件，也参与排名。按当前订阅人数、窗口事件数、记录数、站位人数依次降序。可用于定位两队人同时订阅的一片机关。 |
| `occupied_cells`、`connected_seats` | 采样时有人占用的格数和已连接玩家数。重连保留席位从在线人数中扣除。 |
| `active_chunks`、`resident_cells`、`resident_records` | 模拟中活跃及处于宽限期的格数、索引中存有记录的格数、区域记录总数。 |
| `transferring_seats`、`backpressured_seat_ticks` | 采样时尚有分片待排队的席位数，以及窗口内因可靠队列已达到预留阈值而暂停分片发送的席位 tick 数。一个玩家连续等待三个 tick 计三次。 |
| `changes`、`events`、`patch_packets`、`patch_bytes` | 窗口内玩法提交的区域键变更条数、带空间位置的事件数、实际进入可靠队列的记录分包数及编码字节数。同一个事件发给多人仍只计一次。字节按完整 protobuf 分包计算。握手包、快照、GNS 和 UDP 传输头及重传流量另计。 |

`GET /metrics` 按宿主汇总同批房间样本。`astra_region_hottest_cell_players`、`astra_region_hottest_cell_subscribers` 给出最多人站立、最多人订阅的格子各自的人数。`astra_region_transferring_seats` 反映待发规模。`astra_region_changes_per_simulated_second` 与 `astra_region_patch_bytes_per_simulated_second` 可用于对照玩法写入和发送压力。`astra_region_backpressured_seat_ticks_per_simulated_second` 持续升高时，可按宿主查询仪表盘样本定位具体格子。以上序列为 gauge，直接读取数值。空间热点的房间 ID 和格坐标只出现在仪表盘明细中。

## 玩法与可见性

Go 进程启动时注册玩法 `Mode`。`Options.NewWorld` 创建该房间独立的规则实例。`AdmissionData` 把数据库角色实例编码成该玩法需要的模拟初值。省略适配器时，房间传入紧凑的角色 `data` JSON。玩法配置可设置 tick、容量、录制、可见性和可信战斗事件的处理函数。

玩法可声明 `RoomOptions.SignalNames`，在 tick 的 `TickInput.Signals` 中读取受信服务的请求，按输入顺序返回 `Frame.SignalResults`。可用 `Rooms.Signal` 调用权威宿主。输入和回执各最多 8 KiB，回执在 tick 提交后发布，已采样的输入及结果进入回放。取消时若房间尚未领取请求就跳过执行，若已领取则可能继续提交。跨宿主自带请求超时，调用方在结果不明时应核对原操作。

`VisibleActor` 根据接收者和候选实体的权威状态选择可见实体，本人始终可见。演武场按 `space` 判断。初次加入、重连和后续快照均使用同一策略，每份快照包含当时的完整可见集合。实时事件的非零来源和目标都必须可见。服务端的命中回溯、战斗录制和奖励逻辑仍读取完整的权威状态。

账号大厅可以创建「林地探索」房间。它的地图范围为 72 × 44 格，默认八席，共有 12 名守卫。玩家连续移动时，角色、机关和局部事件按同一空间内的平面九宫格同步，每个区块边长 8 个地图格。守卫在 5.2 格内感知玩家。玩家使用菜单或 R 从倒下状态返回营地。环境边界由 C++ 模拟校验，角色基础属性和该地图的位置沿用 PostgreSQL 存档。[开放世界九宫格与热点](../network/OPEN_WORLD_AOI.md) · [启动容量设置](CONFIGURATION.md#房间频率和容量)

大厅也可进入个人林地。房主按账号授权访问和世界编辑权限，角色位置和持久改动按世界隔离。启用远征恢复后，顶层房有有效检查点时可由新宿主接回原队伍并继续同一局。需要安全重进时，队伍在同一世界的新房集合。以下战斗和掉落规则适用于普通房间。[个人世界与队伍恢复](PLAYER_WORLDS.md)

林地与石室采用地图配置 v1。服务端可用 `-exploration-config` 指向同格式 JSON 文件。入房票据携带地图修订、边界和营地，客户端按区块获取障碍，预测和权威移动调用同一套 C++ 碰撞函数。房间按角色所在区域通过 UDP 发布附近传送门的键、名称、位置和交互半径。目的地与落点由服务器保存。Godot 绘制和交互都使用已经完整收到的区域视图。[默认地图](../../server/game/exploration/layouts.json) · [区域订阅](../network/PROTOCOL.md#开放世界的区域订阅)

对同一个守卫造成伤害，并在击倒时仍占用林地席位的玩家，各自获得一件可拾取物。守卫每个房间实例结算一次。掉落进入 PostgreSQL 后才供客户端查看和拾取，从击倒时算起有效 20 分钟。原房间关闭并从目录移除后，可在同一地图新实例的原坐标领取。拾取需要在线且存活，权威距离最多 1.5 格。事务写入物品、经验、角色修订和资产流水。默认林地印记和 100 经验，每累计 100 经验提升一级。

石室由林地宿主按需创建，同一林地的访客进入同一个两人石室。传送检查角色位置、世界归属和目标席位。满员时保留原席位。返回门将角色送回原林地实例，只要石室仍有访客，普通空闲回收会保留这间林地。

集群宿主先保存角色在源地图的位置并预留目标席位，再以当前宿主代次、源角色和两个房间实例登记传送意图。意图写入后，源房在同一 tick 边界复查过图条件、取得战斗状态并结束旧 UDP 席位。目标票据在安装当前血量、剩余冷却并提交唯一持久席位和完成收据后才交给客户端。暂时失败时，原登录可用同一幂等键重试，活跃宿主也会继续处理。新请求在目标玩法暂停后停止登记，已经登记的传送仍可完成。[战斗交接规则](PLAYER_WORLDS.md#林地与子地图的战斗交接)

传送收据保留 24 小时，UDP 票据沿用目标房间的原到期时间。目标票据过期或原宿主租约失效后，重试返回 HTTP 409 `portal_reentry_required`。Godot 客户端会引导离线玩家回大厅重新进入探索。独立 SDK 调用可读取 `BackendException.Code` 并为同一角色发起普通入房。重新进入后使用所选地图上最近保存的位置和角色成长数据。房间实例、怪物和其他玩家的运行状态沿用探索房间的生命周期。

Windows 强停验收启动两个正式宿主和真实 PostgreSQL，通过 GNS 进入林地，在转移提交时注入数据库故障并强制结束原宿主。原席位的重连凭据已经失效，另一宿主在租约过期后返回重新入场提示，新房间从已保存的坐标入场并保留经验。[生产进程强停验收](../../server/game/native/portal_failover_windows_test.go) · [意图与完成事务的分别故障验收](../../server/platform/backend/member_room_gns_windows_test.go)

`GET /v1/rooms/{room}/exploration?character_id=...` 返回经验与视野内的个人掉落。`POST /v1/rooms/{room}/loot/{drop}/pickup` 拾取。`POST /v1/rooms/{room}/portals/{portal}` 使用 `Idempotency-Key` 通过传送门。两个写接口都提交 `character_id`。使用 `python -u ./server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --cluster` 复现双人战斗、拾取去重、石室满员、返回和跨宿主重登。

运行 `python -u ./server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --cluster` 会覆盖八个实际 GNS 客户端在 35 ms 延迟、15 ms 抖动和 5% 丢包下的票据入房和跨视野移动。C++ 回溯回归用例单独验证同一个实时位置在普通距离下无法命中，权威历史中的有效位置能启动攻击并在冲击 tick 造成伤害。

在 `server` 目录运行八人容量测试与 Go 房间基准。

```powershell
go -C platform test ./core/netcode -run '^TestEightPlayersAndBoundedQueues$' -bench '^BenchmarkRoomTickEightPlayers$' -benchmem
```

容量测试覆盖第九人拒绝、输入队列上限和慢连接隔离。基准测量使用测试规则的单房间 tick 与 Protobuf 快照编码。部署容量还取决于实际 C++ 玩法、GNS 流量和连接规模。

## 多节点房间

各进程使用同一个 PostgreSQL 数据库和 JSON 中的 `host.cluster_key`，带上 `-cluster`，并给每个进程唯一的 `-node`。共享密钥至少 32 字节。分别在两个终端执行以下命令即可在本机启动两个节点。

```powershell
go run ./cmd/astra serve -node lobby -cluster
go run ./cmd/astra serve -node arena-worker -cluster -http 127.0.0.1:7081 -udp 127.0.0.1:7001
```

客户端可以通过任一入口请求房间与大厅操作。创建房间时优先选择房间数较少的可用宿主，房间数相同优先选接收请求的节点。入口遇到节点不可用或已满时会用相同幂等键试下一个宿主。端口和地址使用宿主回传的 `node.udp`，HTTP 保持使用原入口。各节点每两秒更新目录。席位事务确保一个角色在整个集群中最多占用一个席位。匹配票据和已确定的匹配批次保存在 PostgreSQL。各节点通过数据库会话锁协调修改，入口节点退出后其他节点可以继续处理原来的队列。指定房间的整队预留直接送到该房间的宿主。运营台可选择并操作各节点。

入口收到需要转发的 HTTP 请求时，先完整接收限长为 32 KiB 的 JSON 请求体。目录仍指向一个已经停止的宿主时，存活的入口返回 `503 host_unavailable`。目录租约过期后，原房间地址返回 `404 not_found`。[强停宿主验收](../../server/scripts/postgres_host_failover.py)

普通房间空闲五分钟后回收，自动匹配房间的空闲期限为一分钟。活跃连接、重连席位和未过期的占位都算作房间占用。

节点靠 12 秒 PostgreSQL 租约注册。宿主失去租约后停止模拟。房间席位服务按宿主代次和角色登录状态处理占位、释放及重连地址。占位按整组提交，组内任一角色仍在有效房间时会回滚整组。持有有效恢复检查点的房间保留原席位，接管期间隐藏连接地址，接管完成后用原房间 ID 定位新宿主。其余房间在租约过期后释放席位。跨机器部署时给节点配置互相可访问的 `-public-api` HTTPS 源，再提供客户端可达的 `-public-udp`。[席位服务](../../server/platform/services/rooms/admission) · [双宿主占位回归](../../server/platform/backend/room_directory_postgres_test.go) · [重连回归](../../server/platform/backend/room_reconnect_postgres_test.go)

大厅列表、筛选、批量查房和 SSE 通过 `room_listings` 发现顶层房间。权威房间、原始建房请求和角色席位分别由 `hosted_rooms`、`hosted_seats` 保存。若大厅发布记录丢失，按房间 ID 和按条件发票仍可用，另一宿主仍无法占用原角色。持有租约的原宿主在下一次处理到该房间的目录批次中补回发布记录，并唤醒大厅订阅。发布记录随关房和租约回收清理。[恢复验收](../../server/platform/backend/room_listing_recovery_postgres_test.go)

### 权威房间成员流

用游戏会话访问 `GET /v1/rooms/{room}/members/live?character_id={character}`，可通过任一 HTTP 入口订阅。入口按集群目录将请求送到持有房间的宿主，由房间所在的宿主复核游戏会话、角色归属和实际席位。直接申请的席位还要求使用发票时的游戏会话。公开、未列出及子房间使用同一准入条件。HTTP 预留只有在 GNS 加入完成并由权威 tick 排队发送 Welcome 后才成为名单成员。

| SSE 事件 | 内容 |
| --- | --- |
| `snapshot` | `room_id`、十进制字符串 `epoch`、本席 `self` 与其余可见席位 `members`。成员有 `character_id`、`actor_id` 和 `state`。每次新建订阅都从当前快照开始。 |
| `members` | 按权威变更顺序推送 `joins`、`updates`、`leaves` 数组。本席状态变化另有 `self`，以 `actor_id` 更新。 |
| `revoked` | 停止订阅并清空名单。原因是 `left`、`room_closed`、`session_revoked` 或 `authority_lost`。 |

GNS 断线保席期间处于 `reconnecting`，恢复原席后变回 `connected`，Actor ID 与房间 epoch 保持一致。主动离开、踢出或保席超时会移出成员。断线不影响其他成员继续收取变化。每房保留最近 64 次名单变更；接收方落后超过范围时，服务端重发当前快照。会话在可见推送前及每八秒保活时复核。HTTP 连接中断后重新订阅即可获取当前名单。

名单以房间的权威席位为准，聊天订阅和 AOI 不改变名单。可信玩法可在 `Mode.HideRoomMember` 中决定新席是否隐藏，隐藏的席位只会作为本人 `self`（`hidden: true`）返回，其他成员收不到其加入、状态变更或离开。隐藏规则在准入时决定，并保留到同一席位的重连结束。玩法可独立设置 Actor 视图。

C# SDK 通过 `BackendClient.RoomMembershipAsync` 接收类型化事件，`BackendRoomMembershipRoster` 可应用快照与变化。订阅结束或失败时用 `Clear()` 清理本地缓存，再按当前权限重新订阅。PostgreSQL 的 `--cluster` 联测会通过两个真实进程运行 SDK 的 `room-membership` 用例。[双宿主验收](../../server/platform/backend/room_membership_postgres_test.go) · [真实 GNS 验收](../../server/platform/backend/room_membership_gns_windows_test.go) · [C# 联测](../../client/network/Astra.Network.Tests/RoomMembershipChecks.cs)

## 持久玩法与共耕农场

`Mode.Persistent` 使用 `Options.Initial` 定义首次建档的 JSON 数据。同一账号再次创建同一个持久玩法时，会打开同一个世界存档。世界已在线时返回现有房间。宿主丢失后，过期席位按原规则回收，重新打开时从 PostgreSQL 得到最新状态和新的 UDP 票据。房间线程按版本消费已提交数据。

共耕农场演练可通过特殊模式的接口配置和进入。玩家共享六块地，可点击空地播种。当前作物五秒成熟，只能由播种角色收获。`POST /v1/rooms/{room}/farm/{plot}` 接受 `character_id` 和 `operation`（`plant` 或 `harvest`），写入使用 `Idempotency-Key`。地块和作物通过 `farm.graph` 对象图同步。地块更新后客户端显示短暂的播种或收获提示，重连直接显示当前地块。[特殊玩法配置](CONFIGURATION.md#活动与特殊玩法入口) · [状态对象图](../network/STATE_SCHEMA.md#状态对象图)

`python -u ./server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --cluster` 会停止一个已播种的宿主。存活节点恢复原世界、成熟时间和旧操作收据，并验证两次同时收获只发一份物品。

## 大厅筛选与实时更新

玩法可通过 `Mode.Labels` 注册房间和匹配两个入口共用的标签名。`GET /v1/modes` 返回可用名。建房和匹配请求采用 `labels` 字符串字典。自动匹配在原有区服和等级条件之外要求标签相同，新房继承该标签。针对已有房间排队时，只检查请求指定的标签。

自动匹配还接受票据自己的数值属性和对其他票据的闭区间条件。玩法在 `Mode.NumericProperties` 声明可用名。`POST /v1/matchmaking` 可以携带 `"numeric_properties":{"pace":1.75},"numeric_filters":{"pace":{"min":1.5,"max":2}}`。上下界可单独设置。候选组中任意两张票据必须双向满足全部条件，缺少被要求的属性就不能配对。组队以整张票据为单位，等级仍来自服务端角色数据。数值偏好由申请者填写，适用于选队偏好；排名结算使用玩法的权威数据。指定已有房间的请求使用房间标签，数值匹配参数仅用于自动组队。条件随票据存入 PostgreSQL，重复提交核对同一组值和区间。

玩法也可通过 `Mode.StringProperties` 声明字符串匹配属性。`GET /v1/modes` 的 `string_properties` 提供每个属性可用的枚举值，空数组表示接受任意合法值。`POST /v1/matchmaking` 的 `string_properties` 描述这张票据，`string_filters` 为它声明对其他票据的偏好。下例声明本票是中文治疗角色，希望其他票使用相同语言，角色为战士或斥候。

```json
{
  "string_properties": {"role": "healer", "locale": "zh-Hans"},
  "string_filters": {"role": ["fighter", "scout"], "locale": ["zh-Hans"]}
}
```

候选组中的每对票据均需双向满足筛选。所有属性名都需通过，每个属性可命中任一候选值。每个条件可写 1 到 16 个候选值，比较区分大小写。未提供所需属性的票据无法配对。相同候选集合的重复提交复用原票，更改任一条件需先取消。字符串条件和数值条件可以同时使用。字符串属性随自动匹配票据保存，业务房间属性仍通过 `labels` 指定。C# 客户端通过 `BackendMatchOptions` 提交这些字段。[启动配置](CONFIGURATION.md)

`GET /v1/rooms` 保持返回房间数组。查询参数 `mode`、`label.<名>` 和 `min_seats` 限制候选范围。`sort` 可以是 `name`、`fullest` 或 `emptiest`。`limit` 和 `offset` 翻页。集群通过近两秒内的宿主目录快照完成筛选。

经过游戏账号验证的 `GET /v1/live` 用 SSE 推送 `ready`、`rooms`、`notifications` 和 `matchmaking`。加 `scope`、`channel` 可以监听 `chat`，房间频道还要提供 `character_id`。变化只携带事件名，客户端按原有权限接口重新读取数据。服务端在发送前复核会话与聊天权限。Godot 在重连收到 `ready` 时重新读取相关状态，并保留查询作为断网时的补充。代理需允许流式返回，每十二秒有一次保活。每账号可同时打开三个订阅。

### 好友在线状态订阅

游戏会话调用 `PUT /v1/presence/follows/{account}` 关注当前好友，调用 `DELETE` 取消。每个会话可关注 64 人，刷新凭证保留关注，另一次登录使用独立的关注名单。解除好友或任一方拉黑会删除双方所有会话之间的关注，重建好友关系后需要重新关注。`GET /v1/presence/follows` 返回当前可见好友的 `account_id`、`online` 和可选的 `text`。

客户端调用 `POST /v1/presence` 续期 45 秒。`PUT /v1/presence/status` 接受 `{"text":"探索中"}`，更新状态文字并续期。文字最多 160 个 Unicode 字符，提交空串清空。只要账号还有有效的在线会话就显示在线，状态文字取各在线会话中最近一次发布。`DELETE /v1/presence` 让当前会话立即离线并丢弃它的状态文字。异常断线由心跳超时处理，注销后该会话不再计入在线状态。

`GET /v1/presence/live` 首先返回 `presence_snapshot`（`accounts` 数组），之后发送 `presence_delta`（`upsert` 和 `remove` 数组）。客户端用快照替换本地视图，按账号 ID 写入 `upsert`，再移除 `remove` 中的账号。各宿主从共享 PostgreSQL 检查变化，默认轮询周期为 750 毫秒。推送前会重新验证凭证、好友与屏蔽关系。断线重连使用新快照，短时间内的中间状态可以合并。C# SDK 提供 `FollowedPresenceAsync`、`FollowPresenceAsync`、`UnfollowPresenceAsync`、`SetPresenceStatusAsync`、`LeavePresenceAsync` 和 `PresenceLiveAsync`。

## 通用存档集合

`APIOptions.Collections` 注册集合及读写范围，可以提供校验函数。`GET /v1/storage/{collection}/{key}` 读取单个对象，集合入口按 `after` 和 `limit` 分页。`owner_id` 缺省为当前账号。开放读取由集合声明。

客户端向 `PUT /v1/storage/{collection}/{key}` 提交 `value` 和 `revision`。首次创建留下空修订，更新或删除需要当前修订。删除时用查询参数 `revision`。服务端通过 `PutStorageObject` 写入受保护的集合。内置 `preferences` 为本人私有读写，`profile` 允许其他已登录账号读取，`progress` 由服务端写入。

对象的正文是 PostgreSQL `storage_objects.value_data` 的 JSONB 列。同一行还保存归属账号、集合、对象键和修订。角色快照和持久世界分别进入 `characters` 与 `world_states`，钱包余额、道具和资产流水使用各自的关系表。三类数据都由 PostgreSQL 持久化。

集合可声明 `StorageIndex{Name, Path, Kind}`，以点分路径选取嵌套对象字段，`Kind` 取 `number` 或 `string`。新声明在启动事务中回填原有对象，后续写入和索引更新同事务提交，删除对象通过外键清除索引行。索引按严格 JSON 类型取值，跳过缺失字段、JSON null 和类型不符的值。字符串最多 256 个 UTF-8 字节，按字节比较。数字使用 PostgreSQL `NUMERIC` 精确比较，展开为十进制后整数与小数位合计最多 1024 位，超出索引范围的字段在原对象内保留。字段意义变更时使用新的索引名。同一集群内注册过的定义保留在 PostgreSQL，写入时维护已注册的索引字段。各节点按启动配置向玩家公开索引。

`POST /v1/storage/{collection}/query` 缺省查询本人数据，公开集合可指定 `?owner_id=*` 跨账号查询。结果始终按集合和对象的读取权限筛选。单字段简写接受索引名 `index`、精确值 `value`，或闭区间的端点 `min`、`max`。省略操作数时筛选有投影值的对象。查询自己的音量偏好时，可向 `/v1/storage/preferences/query` 发送下列内容。

```json
{"index":"volume","min":25,"max":75,"limit":20}
```

`all` 接受一组必须同时满足的条件。非空的 `any` 要求至少满足其中一项。顶层单字段条件也计入必选项，总共最多八项。每项使用已声明的索引名和同样的操作数，字符串支持精确匹配，数字支持精确匹配和区间。数字使用 JSON 数字，省略或提供 JSON null 表示没有操作数。类型不符、上下限倒置或未向玩家开放索引会返回 400。

`order` 最多引用两个不同的已声明索引，从第一项到第二项依次比较。默认升序，`descending: true` 为降序。排序字段缺席、类型不符或未进入该索引的对象，在对应字段一律排在有值对象后面。合格对象按各排序字段比较，最后以账号 ID 和对象键升序确定并列顺序。可仅指定排序，也可组合使用条件和排序。

```json
{
  "all": [{"index":"category","value":"exploration"}],
  "any": [{"index":"difficulty","min":3},{"index":"featured","value":"yes"}],
  "order":[{"index":"score","descending":true},{"index":"title"}],
  "limit":20
}
```

响应为 `{"objects":[…],"next":"…"}`，默认每页 32 项，最多 64 项。若有下一页，保持调用账号、集合、拥有者、条件、排序和页大小，原样传回字符串 `next` 作为 `after`。续页根据上页末项的排序值和对象标识定位，可跨宿主。对象在翻页期间变动时，各页读取当时已提交的数据。单页数据库查询有四秒预算。C# SDK 的 `BackendStorageQuery` 提供 `All`、`Any` 和 `Order`，数值操作数用 `JsonElement` 保留原始数字。[跨宿主查询验收](../../server/platform/backend/storage_query_postgres_test.go)

### 按对象条件进入存档索引

`StorageIndex.Filter` 决定对象是否进入指定索引。可通过 Go 的 `APIOptions.Collections` 或启动配置的 `storage_indexes` 注册，最多八条条件且全部成立才投影。省略条件时按原字段规则投影。每项在 `path` 和 `field` 中填写一个。点分 `path` 读取对象 JSON。`exists` 接受已经存在的值，包括 JSON `null` 或容器。`eq` 比较字符串、布尔、精确数字或 JSON `null`。`lt`、`lte`、`gt` 和 `gte` 比较数字。缺席字段或比较的类型不符时不匹配。

`field` 读取服务器维护的对象元数据。可选 `owner_id`、`key`、`revision`、`format_version`、`read_access` 和 `server_write_only`。例如 `{"field":"server_write_only","op":"eq","value":false}` 要求仅服务端写入标记为 false。`read_access` 可用 `collection`、`owner` 或 `server`。读取权限仍由集合与对象政策校验。

PostgreSQL 保存相同索引名的统一定义，新注册时回填已有对象。修改值、权限或修订时，对象可在同一事务进入或退出索引。批写、账户导入和运营写入使用同一路径。索引的进入条件与查询端的数字比较均保留十进制精度。变更已登记规则时使用新索引名。 [启动配置示例](CONFIGURATION.md#匹配与存档) · [跨宿主和回滚验收](../../server/platform/backend/storage_index_filters_postgres_test.go)

## 公会、赛事和配置发布

公会 API 提供玩家加入、邀请、聊天和成员管理，运营台可跨公会核对资料、管理成员与会长以及导出名单。[公会与运营协议](GUILDS.md)

赛事由运营台为 `Mode.Ranked` 玩法创建，包含开始、结束和冠军奖品。`GET /v1/tournaments` 返回赛程，`POST /v1/tournaments/{id}/entries` 按角色报名，`GET /v1/tournaments/{id}/leaderboard` 查询胜场。已报名角色在赛期内的权威战斗结果自动计分。赛程结束五秒后开始尝试结算，相关战斗奖励仍在队列时继续等待。排序为胜场降序、角色 ID 升序，至少一胜的第一名获得奖励。

周期赛事支持固定间隔和 UTC 日历规则，按期独立生成报名、排名和奖励记录。[赛事协议](TOURNAMENTS.md)

React 运营台的「运营配置」可发布 JSON、指定生效时间和玩家比例。发布请求需要 `Idempotency-Key`，同一次发布与审计记录一同入库。客户端从 `GET /v1/configs/{key}` 读取当前版本，由该键和账号稳定分桶。未进入新版本的账号可以取其符合条件的较早版本。

## 平台身份与订单验单

在启动配置中启用 `steam.enabled`，填写 `steam.app_id` 和 `steam.web_key`。客户端通过 Steamworks `GetAuthTicketForWebApi` 以 `astra-wanderer` 作为 identity 取得票据，向 `PUT /v1/platforms/steam/identity` 绑定已登录的 Astra 账号。绑定后可通过 `POST /v1/platforms/steam/sessions` 用票据登录。解绑会撤销该渠道签发的游戏会话。[Steam 票据 Web API](https://partner.steamgames.com/doc/webapi/ISteamUserAuth)

`steam.products` 是以 Steam 商品编号为键的 JSON 字典，每项包含 `currency`、含税 `amount` 和游戏奖励 `gold` 或 `item`。未配置商品时暂停验单发货，Steam 身份和既有订单的结算检查仍可使用。`POST /v1/platforms/steam/purchases` 接受 `order_id` 和 `character_id`。服务端读取 `QueryTxn` 的已成功单商品订单，核对绑定账号、价格和货币，再把收据、道具或金币一同入库。同一渠道内按订单编号去重。自动化测试使用模拟响应，发行前用 Steam 测试应用和测试订单联验。[Steam 订单 Web API](https://partner.steamgames.com/doc/webapi/ISteamMicroTxn#QueryTxn)

Go 宿主可独立注册 `PlatformConfig.IdentityVerifier` 和 `PlatformConfig.PurchaseVerifier`。验单需要商品目录。验单返回的 `VerifiedPurchase` 须由可信渠道数据确认唯一订单归属，可以使用同渠道绑定的外部身份 `ExternalAccountID`，也可以使用渠道已核验归属的 Astra 账号 `AccountID`。后者允许只支持验单的渠道接入。平台核对当前游戏会话的账号、角色归属、商品、金额和币种，验单请求只传订单与角色。已发货的运营收据可以在渠道停用后继续查询。[渠道注册与入账](../../server/platform/backend/platforms.go)

### 运营渠道订单

`GET /v1/admin/platform-purchases` 和 `GET /v1/admin/platform-purchases/{provider}/{order}` 均要求 `purchases.read`。列表可组合 `provider`、`account_id`、`order_id` 及 RFC 3339 时间范围 `from`（含）和 `until`（不含），返回 `purchases` 和可选 `next`。续页用原条件及 `after=next`，单页最多 100 条。详情按渠道和订单号定位，返回用于发货的账号、角色、商品、金额、币种、金币和道具。仍可查询相应资产流水时，详情附 `ledger_id`。金额与流水 ID 是十进制字符串，金额使用渠道最小货币单位。

`POST /v1/admin/platform-purchases/{provider}/{order}/reconcile` 要求 `purchases.read`、`purchases.reconcile`、`Idempotency-Key` 和 JSON `reason`。启用的 Steam 适配器通过 `QueryTxn` 查询渠道状态。已成功的订单返回 `outcome: "paid"`。已退款、拒付或平台判为欺诈的订单须与原始渠道、买家、商品、金额及币种相符。Astra 的 Steam 订单只有单件商品，`PartialRefund` 仅在该商品的状态也明确冲销时登记。此接口读取渠道结算结果，不调用 Steam 的退款交易接口。[Steam 状态定义](https://partner.steamgames.com/doc/features/microtransactions/implementation#AppendixA)

已核验的冲销会随原订单持久保留。系统在同一事务写入原金币及物品的反向资产流水、冲销结果、请求回执和审计。资产不足时整笔留待追回，金币和物品余额都保持原值。补足后以新请求键重试，无需再次查询渠道。账号或角色已注销时记录原对象不可用。相同请求继续返回原回执，已冲销订单遇到迟到的「已支付」答复也不会再次发货。详情返回可选 `reversal`，包含冲销原因、追回状态及 UTC 时间。[双宿主退款、拒付与回滚回归](../../server/platform/backend/platform_refunds_postgres_test.go)

Go 宿主可独立配置 `PlatformConfig.OrderVerifier`。它读取已发货订单的结算证据，外部身份使用发货时保留的摘要核对。运营还能发起整单退款，查看订阅账期、自动对账和待处理差异。[退款、订阅与对账](COMMERCE.md) · [渠道能力对照](parity/NAKAMA_PROVIDERS.md)

`recorded_at` 是本服首次成功写入发货收据的时间，与收据及发货在同一事务内提交，重试沿用原值。停用渠道、解绑或账号注销后，可继续查保留的收据。订单页按已发货记录查找，尚未兑换的已付款订单可在渠道对账页查找。[运营台](../admin/README.md) · [双宿主验收](../../server/platform/backend/operator_purchases_postgres_test.go)

## 多房间负载检查

在仓库根目录设置 `ASTRA_NATIVE_DLL` 为构建好的原生 DLL 路径及 `ASTRA_LOAD_ROOMS` 为房间数，再运行 `go -C server test ./game/native -run '^TestExpeditionManyRooms$' -count=1 -v`。每房使用八个独立的本机 UDP 客户端。持续八秒发送移动并检查快照、确认序号和房间隔离，输出 tick 峰值、慢 tick 和快照数据量。

要同时验证匹配、战斗、掉落、存档和席位重连，运行八人探索验收。它使用临时 PostgreSQL、新建角色和正式林地玩法，运行时长由命令行指定。[验收命令与测量范围](../network/QUALITY.md#八人探索与可见字段容量)
