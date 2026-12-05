# Astra 网络协议 v1

[network.proto](../../network/astra/v1/network.proto) 以一个 Protobuf `Packet` 对应一条 GNS 消息。双方在 Join/Welcome 检查 `version=1`。坐标和移动量用整数逻辑单位。Room 的可见状态、业务数据初值与 [Simulation 属性协议](../simulation/PROTOCOL.md) 各自有明确的数据入口。

网络库与参考项目的功能差距、边界和验收见 [实时网络验收](QUALITY.md)。

## 房间和会话

原生客户端的 GNS 对端是权威房间宿主。局域网试玩连接独立运行的服务端进程。P2P、实时游戏流量中继和浏览器实时入房传输都属于范围外项目。[联机实现范围](../server/ARCHITECTURE.md#联机实现范围)

- 在部署开启严格 GNS 模式时，托管客户端通过账号 API 取得短期证书，验证 GNS 签发方和房间公布的宿主身份后发送 `Join`。应用层票据与重连令牌按各自的席位生命周期校验。[GNS 配置与部署](../server/BACKEND.md#公网部署)
- `Join` 以可靠消息发送房间名和入房票据。调用方提供的验票器将票据转换为该房间内的玩家身份和可选的角色初始数据。角色初始数据由服务端提供并限制在 16 KiB。每个席位取得房间内唯一的 Actor ID。Epoch 在新房间实例启动时生成，时间从 tick 0 开始。房间关闭后，其席位和重连令牌失效。
- `Welcome` 可靠发送，并携带时序配置、自己的 Actor ID、32 字节重连令牌、最后已处理的一次性指令序号以及可见角色的快照。玩法记录可以内联，也可以紧随握手分包送达。客户端在收到握手后接受该连接的快照、确认和世界事件。后续消息校验 epoch。
- `Welcome.state_lane_requires_ack` 为 true 时，客户端应用握手后通过可靠消息回送 `WelcomeAck`，携带该次握手的 `Welcome.baseline.epoch` 和 `Welcome.baseline.tick`。独立状态流、快照和玩法输入在服务端收到当前物理连接的正确确认后放行。确认超时采用服务端的入房期限，重连会重新确认。[发送调度](SEND_SCHEDULING.md)
- 秘境使用独立的可靠 `SceneReady`。客户端完成入场场景加载后，提交当前连接的 `Welcome.baseline.epoch` 与 `Welcome.baseline.tick`。房间在原入场期限内收到分配名单上每个当前连接的确认后才开场。重新连接需要重新确认，普通心跳继续上报收到的快照。[秘境开场](../requirements/DUNGEONS.md#组队准备与开场)
- 断线后服务器将持续移动设为零，席位保留至重连窗口到期。持有效令牌的连接可接管旧连接，因此两条连接同时出现时仍然只有一个有效控制者。重连的第一次 `Welcome` 带新基线和已有序号。令牌按房间和席位作用，失效后返回 `RESUME_EXPIRED`。
- 新连接的票据通过验证后，如果对应的玩家身份已经有席位，服务端返回 `IDENTITY_IN_USE`。票据验证失败时返回 `UNAUTHORIZED`。

### 房间准入与权威离席

可信玩法可通过 `RoomPluginHooks.Authorize` 对通过验证的入房票据或重连凭据作出决定。房间在 tick 线程传入已确认的席位身份和上一已提交帧。回调可按 Actor ID 查角色状态，也可按集合和键查房间全局记录。查询返回副本。已登记的拒绝原因使用 1 至 48 个 ASCII 字符，以小写字母开头，支持小写字母、数字及下划线。每个插件最多登记 16 个原因。

拒绝时，申请连接收到 `JOIN_REJECTED`，C# SDK 可通过 `ServerFailureReason` 读取已登记的原因。对提供了有效一次性票据的新入房，拒绝后旧票仍已消费。被拒绝的接管只结束这次申请，已连接的原席继续使用原 Actor 和令牌。

权威世界可在 `Frame.KickActors` 指定当前已模拟的不同席位。平台在验证后按 Actor ID 处理，事件和回放经同一 tick 提交流程。已提交的离席会撤销原重连令牌，移出房间名单，向原连接返回 `KICKED`。下一 tick 将离席作为正常模拟输入，回放校验离席与已记录的决定一致。C# SDK 将 `KICKED` 视为终止当前席位，持原令牌再次入房得到 `RESUME_EXPIRED`。 [真实 GNS 和 C# 回归](../../server/game/native/room_authority_udp_windows_test.go) · [提交和回放回归](../../server/platform/core/netcode/room_world_kick_test.go)

房间运行故障返回 `ROOM_FAILED`。已到达个人世界的 Godot 客户端凭原会话向后端申请安全重进。房间失去宿主权威时返回 `ROOM_AUTHORITY_LOST`，SDK 先按现有重连流程定位原席。显式关房使用 `ROOM_CLOSED`。 [个人世界恢复](../server/PLAYER_WORLDS.md#断线与宿主更替)

开放地图的房主离线导致访客席位结束时，原连接收到 `VISIT_OWNER_OFFLINE`。SDK 结束该席位的重连，Godot 使用自己的存档自动返回。没有收到通知的断线访客可通过恢复接口读到同一原因。[访客与持久写入](../server/PLAYER_WORLDS.md#访客与持久写入)

玩家确认从另一台设备接管后，原连接收到 `SESSION_REPLACED`。SDK 停止使用旧续接凭据，Godot 回到登录页。新设备使用登录响应中的新凭据接回原 Actor 和 epoch，已断线的席位沿用原截止时间。[双设备登录](../server/ACCOUNTS.md#双设备接管)

### 自动重连原席位

Godot 客户端会尝试从短暂断网恢复原席位。嵌入 C# SDK 的调用方可设置 `ClientOptions.Reconnect = new ReconnectPolicy()`，并继续在游戏循环调用 `GameClient.Update`。启用后，已进入的房间遇到应用层静默或 GNS 链路超时，会用原房间、原令牌和原宿主自动重试。重连成功时会收到权威基线，Actor ID 与房间 epoch 保持原值。

默认最多发起 4 次尝试，总预算 12 秒。退避从 250 毫秒翻倍到最多 2 秒，每次准备、连接和入房共用 3 秒，耗尽任一预算即停止。恢复中的握手超时或宿主繁忙可继续退避。主动断开、新连接、手动重连和销毁客户端会取消自动恢复。席位过期、房间关闭、连接被接管、身份或协议拒绝会直接结束本次恢复。`IsReconnecting` 和 `ReconnectAttempts` 可用于界面提示，`CanResume` 表示仍可手动尝试的原席位。

可选 `prepareReconnect` 回调在每次尝试之前运行，接收可取消的 `CancellationToken`。Godot 在严格认证模式下使用它更新临近到期的 UDP 证书，并继续验证原宿主身份。准备失败或超时会停止自动恢复。证书、账号会话和新席位申请由调用方负责。

恢复期间继续保留此前已经入队的动作和未确认固定步输入。恢复到原席后按原序号处理，已经结算的动作返回缓存回执，已过期的动作消耗原序号并返回 `EXPIRED`。新指令可以在回到 `Active` 后提交。旧连接的瞬时事件随断线清空。[SDK 实现](../../client/network/Astra.Network/GameClient.Reconnect.cs) · [真实 UDP 回归](../../server/game/native/reconnect_udp_windows_test.go)

服务端可为每个席位指定重连保留期限。可信 Go 入场逻辑通过 `Admission.Reconnect` 或 `Mode.ReconnectRetention` 选择模式默认、固定时限，或设有最长时限的手动释放策略。时限最多十分钟，按已断开的逻辑席位计算。重连成功后再次掉线时开始新的保留期限。客户端的尝试次数和总预算独立配置。

可信玩法从当前房间取得 `ReconnectHold`，再用 `ReleaseReconnectHold` 提前释放手动保留的席位。句柄绑定当前房间实例、Actor ID 和最后一次物理连接。玩家已经接回或房间完成接管时，需要重新查询。集群服务通过 `Rooms.ReleaseReconnectHold` 确认持久席位删除后返回成功。释放或过期都会废止 UDP 重连凭据。[逐席实现](../../server/platform/core/netcode/reconnect_retention.go) · [跨宿主回归](../../server/platform/backend/seat_reconnect_postgres_test.go)

### 跨宿主恢复同一房间

启用了权威检查点的演练分配在入房票据旁提供 `authority_generation`。客户端可在启动 `GameClient` 时提供 `resolveReconnect`，连接时传入该代次。托管客户端使用原账号会话查询 `GET /v1/rooms/{room}/members/{character}/reconnect`。当前席位有效且宿主就绪时，接口返回 `state: ready`、当前代次和宿主信息。镜像有效且正在接管时返回 `state: recovering`，此时只有 HTTP 轮询，没有 UDP 尝试。过期或失去准入的席位返回 404。新连接继续使用原 UDP 重连令牌，并核对目标 GNS 身份、房间 epoch 和 Actor ID。Godot 的接管总预算为 35 秒。[接管配置](../server/CONFIGURATION.md#玩法配置)

经账号接口确认更换代次后，SDK 可从较早基线恢复。客户端最多保留最近 256 条动作和 1,024 个已分配固定步输入，接受最长 20 秒模拟时间的回退。快照中的确认序号决定要补发哪些原包，补发仍遵守目标宿主的动作提前量和固定步队列容量。已有结算回执的动作补发用于恢复模拟，其原调用者仅收到一次回执。持续移动以重连后的当前方向恢复。超过本地保留范围时结束恢复，以免从不完整的输入序列继续。[C# 和原生 GNS 检查点续跑测试](../../server/game/native/managed_checkpoint_windows_test.go)

## 频率和消息

| 工作 | 默认值 | 控制项 |
| --- | --- | --- |
| 权威模拟与本地预测 | 60 tick/s | `RoomConfig.TicksPerSecond`，与世界规则频率一致 |
| 持续移动 `Move` | 每 2 tick，约 30 次/s | `MoveIntervalTicks` |
| 位置和状态 `Snapshot` | 每 3 tick，约 20 次/s | `SnapshotIntervalTicks` |
| 可靠玩法记录 `RecordPatch` | 每 tick 检查变化 | `RecordIntervalTicks` |
| 可丢弃字段 `RecordProjection` | 随可靠记录的发布节奏 | `RecordProjectionIntervalTicks` |
| 无新移动时回中立 | 12 tick，约 200 ms | `MoveTimeoutTicks` |
| 应用心跳 `Ping/Pong` | 1 s | `ClientOptions.PingInterval` |
| 单次心跳应答期限 | 4 s | `ClientOptions.ProbeTimeout` |
| 应用房间静默期限 | 8 s，设为 0 可关闭 | `ClientOptions.RoomIdleTimeout` |
| 远端插值缓冲 | 100 ms，可按抖动再增最多 100 ms | `InterpolationDelay`、`AdaptInterpolationToJitter`、`MaxAdaptiveInterpolationDelay` |
| 远端短外推 | 最多 2 tick | `ExtrapolationTicks` |
| 服务端历史 | 最近 18 tick，约 300 ms，加最新样本 | `RewindTicks` |
| 一次性指令最大迟到 | 60 tick，约 1 s | `MaxActionAgeTicks` |
| 断线席位保留 | 900 tick，约 15 s | `ResumeTicks` |

GNS 维护连接保活，适配器为已连接会话配置 5 秒超时，实际断线通知也取决于 GNS 的保活时序。应用层 `Ping` 带 nonce，`Pong` 原样回传并附服务端 tick。客户端按当前 epoch 匹配多笔在途心跳，统计发送、应答、过期和在途数，对重复应答去重，并用单调时钟测量 RTT 和抖动。时钟用 RTT 的一半估算单程延迟，在非对称链路上是近似值。持续收不到有效快照、心跳回应、动作确认、事件或记录补丁时，客户端以 `RoomTimedOut` 标记断线原因。GNS 超时原因是 `4001` 或 `5003`，桥接应用关闭、消息超限和身份不符分别使用 `1000`、`2001`、`2002`。[自动重连原席位](#自动重连原席位)

`Ping.observed_snapshot_tick` 随心跳回报该连接最近完整接收的权威快照。宿主按当前连接的 epoch、基线及快照节拍接收递增的回报，原席重新接入时从新基线开始。秘境以它确认玩家已收到开局场景。[秘境就绪](../server/GAMEPLAY_DESIGN.md#秘境组队和回程)

定向近战的回溯视图包含当前攻击者和目标。新受控角色或目标刚出现时，客户端可提交同时包含两者的最新快照。插值缓冲跟上后，继续按显示时刻的插值区间提交。

`Move`、`Snapshot`、`SnapshotPart` 和 `Ping/Pong` 通过允许丢包的传输发送。移动序号严格更新。平面玩法消费最新的持续方向，三维开放世界消费该 tick 最新的 `Move.position`，由客户端填入本地解算的 XYZ。三维房间认可位置后才用它裁决玩法。快照彼此独立，包含完整的可见实体集合及宿主收到的最后移动序号。客户端用该序号和同帧认可的位置识别纠正。后续快照中移除的实体已经离开视野或退出世界。慢客户端的未发快照可被更新的完整快照覆盖。消息上限 64 KiB。 [玩法可见性](../server/BACKEND.md#玩法与可见性) · [三维移动归属](../server/ARCHITECTURE.md#三维开放世界的移动归属)

`Action`、`ActionResult`、`Join/Welcome`、`Failure` 和默认的 `Events` 通过有序可靠传输。一次性指令从 1 开始连续编号。受理时按序号去重并校验年龄、种类和 payload 长度。结果会在有限窗口内缓存，已经结算但缓存淘汰的序号返回 `ALREADY_PROCESSED`。遇到空缺序号返回 `OUT_OF_ORDER`。应用层重复发送不会再次产生战斗效果。事件按权威 tick 和 `WorldEvent.index` 标识，索引是事件在权限筛选前的原始帧位置。重连基线代表重连以前的结果状态。[可丢弃的房间事件](#可丢弃的房间事件)

启用 `RoomOptions.Actions` 后，玩法按动作种类登记调用方和载荷校验。未知种类、授权失败、载荷不合规均返回空载荷的 `REJECTED`。已受理的命令可以在 `Frame.CommandResponses` 中按命令顺序附加最长 512 字节的应答。应答随 `ActionResult.payload` 只发给请求席位，与结果一起缓存，并参与回放校验。

C# SDK 的 `GameClient.RequestAsync` 在现有动作序号上独立等待 `ActionReceipt`。客户端继续调用 `Update`，重连原席位后沿用原序号补发。超时或取消只结束等待，已入队命令仍可能执行。

### 动作缓冲

可信玩法通过 `ActionRegistration.BufferTime` 登记动作可等待的时长，上限 150 ms。房间从收到指令的权威 tick 计算截止时间，时长向下换算成整 tick。世界可以用 `Frame.CommandDeferredUntil` 请求在截止前的未来 tick 重试同一命令。每席每种动作最多留一条，总计最多 16 条。原动作序号与目标保留，最终回执使用实际裁决 tick。同一动作在等待时重复送达会继续等待。角色已离开时缓冲随席释放，超时返回 `EXPIRED`。权威检查点会保留等待中的动作，回放使用记录的命令与决定。[排队实现](../../server/platform/core/netcode/room_action_buffer.go)

### 动作钩子

登记动作时可附加 Go `Before` 与 `After`。前置回调在认证、序号和原始载荷校验通过后读取独立载荷副本，可以拒绝或改写载荷。改写后再次核对动作的大小和自定义校验。每房每 tick 的这些回调合计最多使用 2 毫秒、且不超过 tick 间隔的十分之一。超时、运行异常或改写校验失败都返回该序号的 `REJECTED`。仍在运行的超时回调占用该房的一个前置工作槽，其他动作和模拟继续推进。回调应及时响应取消。

`After` 在权威提交后收到原始载荷、进入模拟的载荷、处理结果和私有回执的副本，也可观察前置钩子的拒绝原因。每房异步处理，最多排队 64 条，单条回调获得 50 毫秒的上下文。运营可检查 `action_observer_failures`。需要可靠落库的作用继续使用已有的持久结算入口。重复请求沿用原结果，回调不会重复执行。 [回放记录](../server/REPLAY.md#版本与校验) · [真实 GNS 回归](../../server/game/native/action_hooks_udp_windows_test.go)

### 大型角色快照

编码后最多 16 KiB 的 `Packet.Snapshot` 直接发送。比这大的快照按整包的编码结果切成 `SnapshotPart`，每片携带相同的 `epoch`、来源 `tick` 和 `total_bytes`。`index` 从 0 开始，非末片携带 16,320 字节，末片携带剩余字节。每片连同外层消息最多 16 KiB，原快照最多 64 KiB，因此最多五片。这也支持单个角色的数据跨片传输。固定版本的 GNS 会把超过 16,500 字节的不可靠消息升为可靠发送，分片低于这一界线。[GNS 发送实现](https://github.com/ValveSoftware/GameNetworkingSockets/blob/fb56c96a24aaf389cd712fbdcae6a3b7e5279987/src/steamnetworkingsockets/clientlib/steamnetworkingsockets_snp.cpp#L327)

可靠动作回执和记录分片先取得发送机会，之后可尝试发送一整组快照分片。完整快照须先通过该席实时字节预算和原生队列水位检查。提交中途遇到原生拒收时跳过该组余片，下次按新的权威 tick 构建快照。入房和重连的 `Welcome` 继续通过可靠通道提供完整角色基线。[发送调度](SEND_SCHEDULING.md)

SDK 在当前连接最多组装一张未完成的快照，按索引接收乱序或重复分片。更晚 tick 的分片或完整快照可以替换未完成的旧快照，重连从新基线重置。只有收齐并验证完整原消息后，才推进可见角色、输入确认、插值和命中回溯所用的来源 tick。缺片期间仍使用最近已收到的完整视图。动作回执继续按可靠通道交付。[C# 接入](../../client/network/Astra.Network/GameClient.cs)

### 角色公开状态

`Actor.data` 是玩法定义的公开载荷。演练和林地编码生命、最大生命、命中半径、出招时刻与下次攻击时刻。网络层负责按视野传递载荷，客户端按玩法解码。[战斗投影协议](../../network/astra/game/v1/combat.proto)

每个可见角色的 `Actor.statuses` 都是当前完整列表，进入九宫格和重连时也随角色基线提供。每项含非零的玩法状态 `id` 和房间绝对到期 tick `expires_at_tick`。到期 tick 为生效区间的右端点，0 表示持续生效。服务端只发布本帧仍有效的状态，同一 ID 只出现一次并按 ID 升序编码。下一张快照中缺席表示状态已被撤销或到期。列表与其他角色数据共同受完整视图的字节预算约束，较大的公共物件基线可以随后通过可靠记录分包发送。

演练和林地的动作 `2` 请求施加增伤，公开状态 `1` 表示权威模拟中实际生效的增伤。客户端按自己或队友的展示时钟处理到期；动作回执单独表示请求处理结果。其他 Buff 的叠加、抑制和可见性由玩法定义，私有属性可以只保留在模拟内。[分层与调度](../server/SCHEDULING.md)

## 逐 tick 玩法输入

`GameClient.TryQueueStepInput(clientTick, payload, out sequence)` 采集一个玩法定义的输入帧。可从 `PredictionStepped` 读取固定步的采样 tick。每席位有独立的连续序号，默认最多保留 32 个未确认输入。队列满时 SDK 返回 false，序号继续留给下一次成功入队。单个 payload 上限为 256 字节，玩法负责解码并校验字段。客户端通过可靠有序的 `InputBatch` 发送连续的 1 到 8 帧。

每个权威 tick 交给 `World.Step` 的 `TickInput.Inputs` 按 Actor ID 和输入序号排序。默认每席位每 tick 最多消费一帧。房间可配置 `InputQueueSize` 和 `InputsPerTick` 来调整积压容量和每步消费上限，`InputQueueSize=0` 关闭此通道。采样 tick 是客户端提供的上下文，实际模拟时间取 `TickInput.Tick`。世界根据玩法规则决定输入效果。空队列产生零帧。

快照、记录补丁和重连基线携带该席位在对应权威状态下已消费的最高序号。SDK 在 `AuthorityUpdated.ConsumedInputSequence` 提供各流自己的水位，`LastInputAcknowledged` 和 `PendingStepInputs` 以快照水位清理本地队列。重连后服务端丢弃旧连接已收但尚未消费的帧，SDK 按基线重送自己仍保留的后缀。只携带令牌的新进程从基线续号。重复样本去重，序号缺口产生协议错误。录制保存实际消费的输入和权威 tick。

## 自定义玩法记录

需要类型化成员、字段级同步和客户端插值的玩法可共用一份 JSON 字段定义。[状态 Schema 协议与接入](STATE_SCHEMA.md)

每条记录以 `collection` 和 `id` 唯一标识，玩法决定值的编码。两个键允许小写 ASCII 字母、数字、点、下划线和连字符，长度分别为 1 至 32 和 1 至 48。单值最多 1,024 字节。`Frame.Records` 提交当步完整的非空间记录，适用于世界时钟或凭 `Owner` 定向发送的任务进度。放在地图上的机关可通过 `Frame.RegionChanges` 发布。

持久化应用可以在事务提交后使用 `Room.OfferWorldState` 向房间提供完整状态。房间每 tick 最多消费一个版本，新的完整版本可覆盖来不及消费的旧版本。玩法在 `TickInput.WorldState` 读取该数据。录制保存实际消费的版本和数据，重放将它交回同一次模拟。这个入口由服务端调用。

### 开放世界的区域订阅

正式探索地图统一使用同一空间内的平面九宫格筛选角色快照、区域记录、局部事件和历史目标可见性。在 `radius: 1` 下，中心格和八个邻格同级发布。单个区块可容纳多个高度。[开放世界九宫格与热点](OPEN_WORLD_AOI.md)

实现 `RegionalWorld.RecordGrid()` 的房间在 `InitialFrame` 提供初始机关记录和位置，以后只在记录新建、修改、移动、删除时提交变更。房间按 `Space`、X 格号、Z 格号建立索引，格号由整数世界坐标向下取整得到。服务器根据每位玩家的权威位置选取同一空间内附近的格子，再应用所有权和玩法可见性过滤。所有记录在同一房间共用键空间。稳定不变的区域仅需在内存中保留其当前值。[玩法发布接口](STATE_SCHEMA.md#发布区域机关)

例如玩家在 A 区域，队友在远处的 B 区域开门。门的变化发给 B 附近的玩家。A 走近时收到门当时的状态，离开时客户端收到移除该键的通知。如果这次解谜还会升起 A 面前的桥，玩法应更新桥所在区域的记录。队伍共同获得的奖励或任务进度可按成员定向发放。区域订阅在一个权威房间内完成，跨宿主拆分地图和持久化世界进度由各自的系统负责。

开门声等瞬时效果可以设置 `WorldEvent.Area = &netcode.EventPosition{Space: spaceID, X: x, Z: z}`。服务端在事件发生的 tick 选取同一空间中订阅事件位置的玩家，并继续检查事件来源、目标 Actor 的可见性。后来走近的玩家从门当前的开合状态开始观察。`Area` 供服务端路由，玩法需要定位音效时可将坐标放入 payload。[状态和效果的顺序](#状态和效果的顺序)

| 范围 | 条数 | 字节 | 达到预算时的处理 |
| --- | ---: | ---: | --- |
| 非空间完整记录 | 65,536 | 32 MiB | 超额的世界输出在提交前报错 |
| 常驻区域索引 | 默认 65,536 | 默认 32 MiB | 地图启动配置 `record_grid.max_records`、`max_bytes` 独立设置。初始化后每步最多提交 4,096 个区域键变更 |
| 一席位筛选后的工作集 | 65,536 | 32 MiB | 超过工作集内存保护值时该席位收到 `RECORD_VIEW_LIMIT` |
| 单个可靠记录分包 | 128 项增删改合计 | 24 KiB | 余项自动分包，同一席每 tick 最多排四个分包，并为控制消息留出队列空间 |

记录的内存预算按集合名、ID、值的字节数及每条 16 字节封装余量计算。小基线随 `Welcome.records` 发送。大基线由 `record_baseline_pending` 声明，后续 `RecordPatch` 通过有序可靠通道发送。分包共享 epoch、来源 tick 和已消费输入序号，`part_index` 从零递增，最后一包的 `more_parts` 为 false。SDK 收齐后一次更新 `Records` 并触发 `AuthorityUpdated`，首批完成后 `RecordsReady` 为 true。跨区时旧视图保留到新一批全部收到，传输期间的新变化会在后续批次合并。断线会清理未完成的批次，重连重新建立基线。角色移动继续使用独立的 `Snapshot`。

### 记录发布节奏

房间可以单独安排可靠记录何时检查并发布。两个发布时机之间的变化合并为当时的可见视图。玩家跨区后，记录的增删在下一次发布时根据当前位置计算。定时发布可在启动配置设为手动。暂停期间，权威模拟、快照、心跳、动作回执和即时事件继续推进。加入和重连仍按当前可见内容发送基线，已安排的发布和已开始的分片继续排空。[房间启动配置](../server/CONFIGURATION.md#房间频率和容量)

持有 `netcode.Room` 的可信 Go 调用方可以用 `PublishRecordsNow(ctx)` 在房间应用请求的 tick 安排发布。它返回时表示房间已接受安排。分片积压的席位随后按最新的权威视图补上所欠的发布。`SetRecordInterval(ctx, everyTicks)` 调整本房的自动间隔，`0` 暂停后续安排，正值从调用被应用的 tick 起算，间隔到期后开始发布。多次同 tick 请求合并为一次发布，既定的周期继续按原相位运行。

这两个方法都等待房间处理请求，调用方应在房间同步回调外使用。

### 可丢弃的字段更新

`Welcome.state_contracts` 在 `unreliable_fields` 列出玩法声明的字段。`Welcome.records` 或可靠 `RecordPatch` 提供字段初值和可见范围内的新增或移除。通过 GNS 不可靠发送的 `RecordProjection` 携带来源 `epoch`、`tick` 与若干个当前绝对值。每项的 `anchor_tick` 指向该席位最近一次接收这条键的可靠建立版本，记录分片在最终一片抵达后一起提交。SDK 按键验证已提交的建立版本和递增的来源 tick。更新先于可靠建立抵达、对象已移除或来源属于其他连接时，SDK 丢弃不适用的值。

服务端在发布时重查区域、所有者及玩法可见性。每席最多一批待发，每包最多 128 项且编码上限 16 KiB。记录较多时按预算轮转取值。稳定值也会再次发送，接收后可补齐丢失的变化。可丢弃包单独维护字段的来源 tick，`RecordsTick`、已消费输入序号和 `AfterRecords` 继续基于可靠记录。[Schema 和 C# 接入](STATE_SCHEMA.md#可丢弃字段)

设置 `record_projection_interval_ticks` 为正值时独立发布，为 `0` 时跟随可靠记录。可信 Go 代码也可从房间同步回调外请求 `PublishRecordProjectionNow(ctx)`，在指定步安排一次字段采样。字段尚未建立的席位等可靠记录到达后才能接收其更新。[启动配置](../server/CONFIGURATION.md#房间频率和容量)

### 状态和效果的顺序

玩法可给 `WorldEvent` 设置 `AfterRecords: true`，让它在同一可靠状态 lane 跟随覆盖该事件 tick 的记录视图。门改变时在同一步更新区域记录并发出声音事件。共耕农场在收到持久地块的新投影时，使用同一方式把播种和收获提示排在地块更新之后。独立的即时战斗反馈使用控制 lane，两个 lane 之间允许先后到达顺序变化。

记录可能把数个 tick 的变化合并。依赖记录的 `Events` 用 `after_records_tick` 指向实际发送的完整记录版本。某席位当前记录没有变化时，依赖可以指向已发出的较早版本，省去空补丁。服务端将事件排在记录的最后一片之后，后续记录排在该事件之后。C# SDK 检查 `RecordsReady` 和已应用的版本，先调用 `AuthorityUpdated`，再向游戏公开 `GameClient.Events`。同一次 `Update` 内如果继续提交了更高版本，游戏读取的是最新完整视图。

即时可靠事件和依赖记录的可靠事件分别按来源 tick 保序，可以在同一来源 tick 各有一批。后续即时事件可先于正在等待记录的较早事件抵达。记录队列每席每 tick 最多排四个补丁分片或事件消息，和快照、心跳及动作回执的调度预算独立。待交付依赖每席最多 256 批和 1 MiB。越过上限时服务端结束该连接，玩家可按原席位重连。长期积压的同一连接仍受 GNS 的可靠流带宽约束。

等待中的事件在玩家离开可见范围时撤销。换连接或重连时从当前权威记录建立基线，清空旧的瞬时效果。玩法结算、权威事件观察和录像仍使用原事件的发生 tick。[Go 发布实现](../../server/platform/core/netcode/record_events.go) · [C# 接收顺序](../../client/network/Astra.Network/RoomEventStream.cs)

### 房间事件收件人

事件索引是该 tick 输出中的零基位置。同一批投影可因收件人、视野或发送通道筛掉部分索引。服务端与 SDK 支持的索引范围为 0 至 543。普通房间默认每 tick 最多 64 个事件，远征按启动时确定的容量计算预算。每个来源 tick 在每条可靠通道产生至多一个批次，并检查该批次的字节数。

受信的玩法在 `Frame.Events` 中设置 `WorldEvent.Recipients`。`EventRecipients.Only` 留为 `nil` 时从全房已握手席位开始筛选，显式空列表的收件人为空。填入一个或多个 Actor ID 时只考虑那些席位。`Except` 在上述范围中移除指定席位。名单使用当前房间的 Actor ID，入列的席位还需要满足事件的 `Area`、来源和目标角色可见性。已离席的 ID 不再匹配。

```go
frame.Events = append(frame.Events, netcode.WorldEvent{
    Kind:         noticeKind,
    Payload:      payload,
    Recipients:   &netcode.EventRecipients{Only: []netcode.ActorID{recipient}},
    AfterRecords: true,
})
```

这个例子将事件排在该席位的完整记录之后。普通定向事件可省略 `AfterRecords`，使用即时可靠队列。玩法负责验证名单来源。例如只把私有反馈发给已验证的命令发起者，直接使用 `Command.Actor`。来自其他宿主的受信房间信号也由 `World.Step` 核对目标并发布。[房间信号](../server/BACKEND.md#玩法与可见性)

两张名单各最多提交 64 个非零 ID，进入权威投影前排序去重。服务端仅向通过筛选的连接编码玩法 payload，名单随权威帧用于录像校验。含定向事件的批次向各宿主回调分别提供独立副本。C# 继续从 `GameClient.Events` 读取，`WorldNotice.Index` 是筛选前的原始帧索引，在不同客户端可能出现间隔。需要重连后仍可读取的奖励和进度使用持久数据或授权记录。[房间录像](../server/REPLAY.md)

### 可丢弃的房间事件

玩法可以为短时粒子、足音等表现设置 `WorldEvent.Unreliable: true`。房间在提交权威帧后，按事件发生时的 `Recipients`、`Area` 及来源和目标角色的可见性选取收件人。即时可靠、依赖记录的可靠事件和可丢弃事件同一 tick 可各有一批，均保留原始帧索引。`AfterRecords` 专用于可靠事件，同时设置两个标记会产生无效帧错误。事件的交付选择也参与录制校验。[Go 事件实现](../../server/platform/core/netcode/record_events.go)

每个席位最多保留一批待发的可丢弃事件，由更新的可见批次替换。可丢弃事件包的编码上限为 16 KiB，保留预算内按帧索引排列的前段。网络循环先处理可靠回执、快照、心跳与可靠记录，再尝试投递可丢弃事件。可靠消息因拥塞暂未送出时，跳过该轮的可丢弃事件。服务端只尝试一次，遇到拥塞直接丢弃。

可丢弃事件复用现有 `Events` 消息，由 GNS 标识投递类型。C# 从 `GameClient.Events` 读取，使用 `WorldNotice.Unreliable` 识别这类事件。SDK 为它们单独记录已接收的 tick，丢弃这条流上的重复与旧批次。加入和重连会以当前房间基线重置该进度。[C# 事件实现](../../client/network/Astra.Network/RoomEventStream.cs)

## 一次权威 tick

1. 清理已失效席位，读取本 tick 的有界收件批次。先处理席位变更，再为活跃玩家准备移动方向和一次性指令。移动使用最新有效序号。
2. 将一次性指令按 Actor ID、同一 Actor 的指令序号排序。检查指令时间窗口和历史采样参数，可查询的历史结束于上一个权威 tick。
3. 调用 `World.Step`。世界可读取历史位置和记录来校验指令，规则的效果结算在当前 tick。
4. 保存本 tick 的投影与录制，回复指令结果，并生成每个新席位的基线。快照按配置的频率发送。符合可见性规则的世界事件在各自队列向已握手的连接交付。

「林地探索」的近战 `Action.kind = 1` 以两个小端 `uint32` 组成 payload，先发本人的 `motion_revision`，再发目标 NPC 的 Actor ID。服务端用 `Command.ViewedActor` 采样双方的历史位置，检查当时的可见性、双方生存状态、本人的运动版本和攻击距离。当前 tick 仍校验双方存活、攻击者前摇和冷却。通过校验后在冲击 tick 结算该次攻击，同时检查目标仍存活。「港湾演练」用冲击时的位置判定。

两个模式都会给服务端接受的玩家近战前摇事件附上该动作的 `PredictionOrigin`，ordinal 为 `0`。本地角色可以在按键时开始前摇，并通过这个标识接续确认的动画。其他玩家等服务端前摇事件再播放。命中、落空和伤害由服务端结算，保持各自的事件标识。

启用掉落的探索房间在 NPC 击倒事件 `kind = 4` 的公开 payload 中发送两个小端 `int32` 坐标 `x, z`，共 8 字节。服务端在 `WorldEvent.ServerData` 保存按 Actor ID 排序的小端 `uint32` 贡献者列表，供后端为各人生成掉落。房间录像校验涵盖公开与服务端两部分，客户端协议只编码公开字段。拾取和传送使用账号 HTTP 接口，成功传送后的目标房通过 `Join/Welcome` 建立实时 UDP 会话。

一个房间的 tick 只由一个 goroutine 驱动。网络循环不会等待房间读取输入。每房间及每连接的输入都有上限，压力下优先丢弃持续移动和测时包。可靠队列塞满时释放该连接，席位可以在窗口内重连。世界规则工厂和录制调用方负责控制处理时间。

## 命中回溯

联机模拟的范围以服务端架构文档为准。命中回溯在当前权威步读历史投影，客户端预测重演维护本机预测。整世界回滚属于范围外项目。[联机实现范围](../server/ARCHITECTURE.md#联机实现范围)

- `Action.view` 携带客户端用于远端插值的两帧权威 tick 和比例。比例以 1/65536 为单位，单帧保持用两个相同 tick 和比例 0。宿主通过必填字段 `Welcome.max_view_extrapolation_ticks` 公布外推上限，SDK 取本机设置和房间上限的较小值。外推期间提交最后两帧，插值比例为 0，`extrapolation_fraction` 以 1/65536 tick 表示向前推算的时长。
- 房间验证比例、历史窗口、当前连接的基线和快照发布节奏。缺少视图采样、采样无效或过期时，按最新完成的权威 tick 处理。
- `Command.ViewTick` 是所用离散状态的 tick。插值取下界帧状态，跨显隐或传送时保持下界姿态。外推取上界帧状态，仅在两帧都可见且运动版本、场景连续时按两帧速度推算。服务端将外推采样时间限制到最新完成的模拟 tick。`Command.ViewedActor` 用整数计算和取整，玩法可传入与快照相同的可见性规则。
- `History.ActorAt` 读取单 tick 的权威 Actor。`RecordHistory.RecordAt` 读取同一历史窗口里的门、机关等命名数据，返回副本和实际采样 tick。世界可组合这些读取执行当前 tick 的玩法判定。运行中的房间和离线重放都提供这些接口。

## 预测、插值与重放

1. 本机角色按固定 tick 应用输入，C# 调用共享的 C++ 位移函数。收到较新的 tick `S` 时，恢复 `S` 的权威状态，依序重放已记录的 `S+1` 至本机当前 tick 的输入。任意玩法可用 `RollbackBuffer<TState, TInput>` 接入同一流程。输入和状态应是不可变的值，模拟步进只返回状态，外部效果由玩法单独处理。
2. 渲染位置保留小误差的偏移并按半衰期衰减。位置跨过阈值、场景或运动连续版本变化、历史不足时，直接重置到权威状态或重放后的结果。`motion_revision` 在传送等不连续移动时递增。
3. 远端状态用 `SnapshotTimeline<T>` 按 tick 排序、选取采样区间并限制外推。`GameClient.RemoteRenderTick` 供玩法复用同一个渲染时间。渲染时间落后于估计的服务端时间且单调前进，缓冲随快照到达抖动增加，并在恢复稳定后逐步缩短。场景或运动连续版本变化时，Actor 在快照对应的 tick 切换位置。
4. 完整录制按行保存初始化、成员变更、持续输入、有效指令、已提交的外部状态和输出摘要。关闭房间时写入最后一个 tick。`Replay` 以同一规则从 tick 0 重建世界，逐 tick 校验 Actor、记录、事件和指令结算。`ReplayPrefix` 可验证没有尾记录或最后一行只写了一部分的文件，并报告最后验证的 tick。`ReplayDivergence` 报告首个分歧 tick 和两个摘要。中途存档恢复需要世界规则提供自己的完整状态。

`GameClient.PredictionStepped` 通知新预测的固定 tick。`AuthorityUpdated` 在快照或记录更新已应用后通知，可在回调内读取对应数据。遇到加入和重连的基线时用 `RollbackBuffer.Reset`，后续把同一条权威流的状态和 tick 交给 `Reconcile`。记录补丁只在状态变化时产生。

`GameClient.TryQueuePredictedAction` 使用原有 `Action` 和序号。`PredictionChanged` 在入队、确认或拒绝时通知应用。可靠指令重连时保留原序号和待确认表现。收到已处理但具体结果已被回收的响应，或失去原席位时，应用收到 `Uncertain` 并从权威状态重建相关表现。预测通知不提交游戏数据。

### 配对预测实体与表现事件

权威世界可用 `Command.PredictionOrigin(ordinal)` 或 `StepInput.PredictionOrigin(ordinal)` 给 `ActorState.Origin` 或 `WorldEvent.Origin` 赋值。标识由当前房间 epoch、发起席位的 Actor ID、输入流、输入序号和输出序号组成。一次输入可产生多个实体或事件，各自使用不同的输出序号。实体与事件分别配对，同一个输出序号可在两类中各用一次。权威实体保留自己的 Actor ID，并在同一实体的各帧保留来源标识。来源由受信的玩法模拟写入，随可见实体、已授权事件和回放校验一起传递。

客户端成功排入一次动作或固定步输入后，可用已分配的序号注册本地表现。例如一个动作生成一枚投射物和一次施法闪光。

```csharp
if (client.TryQueueAction(kind, payload, out var sequence))
{
    if (client.TryPredictSpawn(PredictionStream.Action, sequence, 0, out var handle))
        ShowPredictedProjectile(handle);
    if (client.TryPredictEffect(PredictionStream.Action, sequence, 0))
        PlayCastFlash();
}
```

`PredictedSpawnChanged` 报告本地实体的生命周期。收到匹配实体时，使用同一个 `Handle` 关联权威 Actor ID。遍历 `LatestActors` 时可用 `TryGetPredictedSpawn` 取得已经存在的表现句柄。已确认的实体从当前可见快照消失时收到 `Removed`。同一个 Actor ID 换了来源标识时，插值和命中回溯将两段运动视为不连续。`PredictedEffectChanged` 报告表现事件的确认和撤回。一次性声音或粒子可消费 `PresentationEvents`，其中匹配到本地展示记录的权威事件会去重。需要权威结果的玩法继续读取完整的 `Events`。

成功的动作回执允许预测继续等待对应输出。快照确认输入序号时，依赖记录的事件仍可能在路上。SDK 依据实际实体或事件标识确认，按拒绝、过期或不可确定状态通知玩法，并按 `ClientOptions.PredictionHistoryTicks` 保留近期去重状态。`RollbackBuffer.Reconcile` 重演期间会拦住新预测表现。原席重连时，已匹配和待确认的实体都可按可靠基线重新关联。换到新席位或房间时会清理旧预测。[预测实体参考实现](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/sdk/src/predict/predictedSpawns.ts) · [预测事件参考实现](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/sdk/src/predict/predictedEventChannel.ts)

每个客户端最多跟踪 1,024 个本地预测实体、1,024 个本地预测事件和 4,096 个近期权威表现事件来源。预测注册达到容量上限时返回 `false`，权威实体和事件仍沿原有路径接收。
