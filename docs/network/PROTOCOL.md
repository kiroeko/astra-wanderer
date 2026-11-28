# Astra 网络协议 v1

[network.proto](../../network/astra/v1/network.proto) 以一个 Protobuf `Packet` 对应一条 GNS 消息。双方在 Join/Welcome 检查 `version=1`。坐标和移动量用整数逻辑单位。Room 的可见状态、业务数据初值与 [Simulation 属性协议](../simulation/PROTOCOL.md) 各自有明确的数据入口。

网络库与参考项目的功能差距、边界和验收见 [实时网络验收](QUALITY.md)。

## 房间和会话

- 在部署开启严格 GNS 模式时，托管客户端通过账号 API 取得短期证书，验证 GNS 签发方和房间公布的宿主身份后发送 `Join`。应用层票据与重连令牌按各自的席位生命周期校验。[GNS 配置与部署](../server/BACKEND.md#公网部署)
- `Join` 以可靠消息发送房间名和入房票据。调用方提供的验票器将票据转换为该房间内的玩家身份和可选的角色初始数据。角色初始数据由服务端提供并限制在 16 KiB。每个席位取得房间内唯一的 Actor ID。Epoch 在新房间实例启动时生成，时间从 tick 0 开始。房间关闭后，其席位和重连令牌失效。
- `Welcome` 可靠发送，并携带时序配置、自己的 Actor ID、32 字节重连令牌、最后已处理的一次性指令序号和接收者的完整可见状态。客户端在收到它以后才接受该连接的快照、确认和世界事件。后续消息校验 epoch。
- 断线后服务器将持续移动设为零，席位保留至重连窗口到期。持有效令牌的连接可接管旧连接，因此两条连接同时出现时仍然只有一个有效控制者。重连的第一次 `Welcome` 带新基线和已有序号。令牌按房间和席位作用，失效后返回 `RESUME_EXPIRED`。
- 新连接的票据通过验证后，如果对应的玩家身份已经有席位，服务端返回 `IDENTITY_IN_USE`。票据验证失败时返回 `UNAUTHORIZED`。

## 频率和消息

| 工作 | 默认值 | 控制项 |
| --- | --- | --- |
| 权威模拟与本地预测 | 60 tick/s | `RoomConfig.TicksPerSecond`，与世界规则频率一致 |
| 持续移动 `Move` | 每 2 tick，约 30 次/s | `MoveIntervalTicks` |
| 位置和状态 `Snapshot` | 每 3 tick，约 20 次/s | `SnapshotIntervalTicks` |
| 无新移动时回中立 | 12 tick，约 200 ms | `MoveTimeoutTicks` |
| 应用心跳 `Ping/Pong` | 1 s | `ClientOptions.PingInterval` |
| 单次心跳应答期限 | 4 s | `ClientOptions.ProbeTimeout` |
| 应用房间静默期限 | 8 s，设为 0 可关闭 | `ClientOptions.RoomIdleTimeout` |
| 远端插值缓冲 | 100 ms，可按抖动再增最多 100 ms | `InterpolationDelay`、`AdaptInterpolationToJitter`、`MaxAdaptiveInterpolationDelay` |
| 远端短外推 | 最多 2 tick | `ExtrapolationTicks` |
| 服务端历史 | 最近 18 tick，约 300 ms，加最新样本 | `RewindTicks` |
| 一次性指令最大迟到 | 60 tick，约 1 s | `MaxActionAgeTicks` |
| 断线席位保留 | 900 tick，约 15 s | `ResumeTicks` |

GNS 维护连接保活，当前适配器的已连接超时为 5 秒。应用层 `Ping` 带 nonce，`Pong` 原样回传并附服务端 tick。客户端按当前 epoch 匹配多笔在途心跳，统计发送、应答、过期和在途数，对重复应答去重，并用单调时钟测量 RTT 和抖动。时钟用 RTT 的一半估算单程延迟，在非对称链路上是近似值。持续收不到有效快照、心跳回应、动作确认、事件或记录补丁时，客户端以 `RoomTimedOut` 标记断线原因，原席位可按既有流程重连。

`Move`、`Snapshot` 和 `Ping/Pong` 不要求可靠重传。移动包携带完整的持续输入状态，序号严格更新时才替换之前的方向。快照彼此独立，包含接收者当时的完整可见实体集合和最后移动序号。后续快照中移除的实体已经离开视野或退出世界。慢客户端的未发快照可被更新的快照覆盖。消息上限 64 KiB。玩法可见性配置见 [持久化后端](../server/BACKEND.md#玩法与可见性)。

`Action`、`ActionResult`、`Events`、`Join/Welcome` 和 `Failure` 通过有序可靠传输。一次性指令从 1 开始连续编号。受理时按序号去重并校验年龄、种类和 payload 长度。结果会在有限窗口内缓存，已经结算但缓存淘汰的序号返回 `ALREADY_PROCESSED`。遇到空缺序号返回 `OUT_OF_ORDER`。应用层重复发送不会再次产生战斗效果。战斗事件按 tick 和列表下标标识，重连基线代表重连以前的结果状态。

## 逐 tick 玩法输入

`GameClient.TryQueueStepInput(clientTick, payload, out sequence)` 采集一个玩法定义的输入帧。可从 `PredictionStepped` 读取固定步的采样 tick。每席位有独立的连续序号，默认最多保留 32 个未确认输入。队列满时 SDK 返回 false，序号继续留给下一次成功入队。单个 payload 上限为 256 字节，玩法负责解码并校验字段。客户端通过可靠有序的 `InputBatch` 发送连续的 1 到 8 帧。

每个权威 tick 交给 `World.Step` 的 `TickInput.Inputs` 按 Actor ID 和输入序号排序。默认每席位每 tick 最多消费一帧。房间可配置 `InputQueueSize` 和 `InputsPerTick` 来调整积压容量和每步消费上限，`InputQueueSize=0` 关闭此通道。采样 tick 是客户端提供的上下文，实际模拟时间取 `TickInput.Tick`。世界根据玩法规则决定输入效果。空队列产生零帧。

快照、记录补丁和重连基线携带该席位在对应权威状态下已消费的最高序号。SDK 在 `AuthorityUpdated.ConsumedInputSequence` 提供各流自己的水位，`LastInputAcknowledged` 和 `PendingStepInputs` 以快照水位清理本地队列。重连后服务端丢弃旧连接已收但尚未消费的帧，SDK 按基线重送自己仍保留的后缀。只携带令牌的新进程从基线续号。重复样本去重，序号缺口产生协议错误。录制保存实际消费的输入和权威 tick。

## 自定义玩法记录

需要类型化成员、字段级同步和客户端插值的玩法可共用一份 JSON 字段定义。[状态 Schema 协议与接入](STATE_SCHEMA.md)

`Frame.Records` 是当前玩法记录的完整集合。每条记录以 `collection` 和 `id` 唯一标识，玩法决定值的编码。两个键只允许小写 ASCII 字母、数字、点、下划线和连字符，长度分别为 1 至 32 和 1 至 48。每条值最多 1024 字节。服务器按键排序并持有值的副本。

| 范围 | 条数上限 | 字节预算 | 超额处理 |
| --- | ---: | ---: | --- |
| 玩法每 tick 提交的整房记录 | 1024 | 256 KiB | 世界输出无效，初始化或当前步返回错误 |
| 每个席位经过 `Owner` 和 `VisibleRecord` 筛选后的完整可见集合 | 128 | 24 KiB | 仅该连接收到 `FAILURE_CODE_RECORD_VIEW_LIMIT` 并断开，其他席位继续同步 |

两个预算都按每条记录的集合名、ID 和值的字节数，再加固定 16 字节封装余量计算。范围包含等号。已取得令牌的席位可在订阅缩小后、重连期限内重建基线。首次基线就超额的席位在下一 tick 释放，新加入时按正常流程取得票据。

首次加入和重连通过 `Welcome.records` 提供完整的可见记录。后续 `RecordPatch` 走有序可靠通道，只包含变化的值和不再可见的键。单个 tick 更换全部订阅时，同一个包可含最多 128 个旧键删除和 128 个新值写入。两个端点各自受 24 KiB 预算限制，序列化整包上限为 64 KiB。客户端以 epoch 和 tick 应用补丁，并在最新基线重建 `GameClient.Records`。高频角色移动继续取各自独立的 `Snapshot`。

持久化应用可以在事务提交后使用 `Room.OfferWorldState` 提交完整状态。房间每 tick 最多消费一个版本，新的完整版本可覆盖来不及消费的旧版本。模式在 `TickInput.WorldState` 读取该数据。录制保存实际消费的版本和数据，重放将它交回同一次模拟。这个入口由服务端调用。

## 一次权威 tick

1. 清理已失效席位，读取本 tick 的有界收件批次。先处理席位变更，再为活跃玩家准备移动方向和一次性指令。移动使用最新有效序号。
2. 将一次性指令按 Actor ID、同一 Actor 的指令序号排序。检查指令时间窗口和历史采样参数，可查询的历史结束于上一个权威 tick。
3. 调用 `World.Step`。世界可读取历史位置和记录来校验指令，规则的效果结算在当前 tick。
4. 保存本 tick 的投影与录制，回复指令结果，并生成每个新席位的基线。快照按配置的频率发送。本 tick 的世界事件发给已握手的连接。

「林地探索」的近战 `Action.kind = 1` 以两个小端 `uint32` 组成 payload，先发本人的 `motion_revision`，再发目标 NPC 的 Actor ID。服务端用 `Command.ViewedActor` 采样双方的历史位置，检查当时的可见性、双方生存状态、本人的运动版本和攻击距离。当前 tick 仍校验双方存活、攻击者前摇和冷却。通过校验后在冲击 tick 结算该次攻击，同时检查目标仍存活。「港湾演练」用冲击时的位置判定。

启用掉落的探索房间在 NPC 击倒事件 `kind = 4` 的玩法 payload 中附带两个小端 `int32` 坐标 `x, z`，以及按 Actor ID 排序的小端 `uint32` 贡献者列表。Go 后端根据该权威事件生成个人掉落。拾取和传送使用账号 HTTP 接口，成功传送后的目标房通过 `Join/Welcome` 建立实时 UDP 会话。

一个房间的 tick 只由一个 goroutine 驱动。网络循环不会等待房间读取输入。每房间及每连接的输入都有上限，压力下优先丢弃持续移动和测时包。可靠队列塞满时释放该连接，席位可以在窗口内重连。世界规则工厂和录制调用方负责控制处理时间。

## 命中回溯

- `Action.view` 携带客户端用于远端插值的两帧权威 tick 和比例。比例以 1/65536 为单位，单帧保持用两个相同 tick 和比例 0。新宿主在 `Welcome.max_view_extrapolation_ticks` 公布外推上限，SDK 取本机设置和房间上限的较小值。外推期间提交最后两帧，插值比例为 0，`extrapolation_fraction` 以 1/65536 tick 表示向前推算的时长。省略协商字段的宿主收到最新权威帧。
- 房间验证比例、历史窗口、当前连接的基线和快照发布节奏。无效或过期的 `view` 按最新完成的权威 tick 处理。只有旧 `view_tick` 字段时，按原有规则限制到历史窗口。
- `Command.ViewTick` 是所用离散状态的 tick。插值取下界帧状态，跨显隐或传送时保持下界姿态。外推取上界帧状态，仅在两帧都可见且运动版本、场景连续时按两帧速度推算。服务端将外推采样时间限制到最新完成的模拟 tick。`Command.ViewedActor` 用整数计算和取整，玩法可传入与快照相同的可见性规则。
- `History.ActorAt` 读取单 tick 的权威 Actor。`RecordHistory.RecordAt` 读取同一历史窗口里的门、机关等命名数据，返回副本和实际采样 tick。世界可组合这些读取执行当前 tick 的玩法判定。运行中的房间和离线重放都提供这些接口。

## 预测、插值与重放

1. 本机角色按固定 tick 应用输入，C# 调用共享的 C++ 位移函数。收到较新的 tick `S` 时，恢复 `S` 的权威状态，依序重放已记录的 `S+1` 至本机当前 tick 的输入。任意玩法可用 `RollbackBuffer<TState, TInput>` 接入同一流程。输入和状态应是不可变的值，模拟步进只返回状态，外部效果由玩法单独处理。
2. 渲染位置保留小误差的偏移并按半衰期衰减。位置跨过阈值、场景或运动连续版本变化、历史不足时，直接重置到权威状态或重放后的结果。`motion_revision` 在传送等不连续移动时递增。
3. 远端状态用 `SnapshotTimeline<T>` 按 tick 排序、选取采样区间并限制外推。`GameClient.RemoteRenderTick` 供玩法复用同一个渲染时间。渲染时间落后于估计的服务端时间且单调前进，缓冲随快照到达抖动增加，并在恢复稳定后逐步缩短。场景或运动连续版本变化时，Actor 在快照对应的 tick 切换位置。
4. 完整录制按行保存初始化、成员变更、持续输入、有效指令、已提交的外部状态和输出摘要。关闭房间时写入最后一个 tick。`Replay` 以同一规则从 tick 0 重建世界，逐 tick 校验 Actor、记录、事件和指令结算。`ReplayPrefix` 可验证没有尾记录或最后一行只写了一部分的文件，并报告最后验证的 tick。`ReplayDivergence` 报告首个分歧 tick 和两个摘要。中途存档恢复需要世界规则提供自己的完整状态。

`GameClient.PredictionStepped` 通知新预测的固定 tick。`AuthorityUpdated` 在快照或记录更新已应用后通知，可在回调内读取对应数据。遇到加入和重连的基线时用 `RollbackBuffer.Reset`，后续把同一条权威流的状态和 tick 交给 `Reconcile`。记录补丁只在状态变化时产生。

`GameClient.TryQueuePredictedAction` 使用原有 `Action` 和序号。`PredictionChanged` 在入队、确认或拒绝时通知应用。可靠指令重连时保留原序号和待确认表现。收到已处理但具体结果已被回收的响应，或失去原席位时，应用收到 `Uncertain` 并从权威状态重建相关表现。预测通知不提交游戏数据。
