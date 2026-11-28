# 实时网络功能差距与验收

本清单覆盖 Go 房间库、GameNetworkingSockets 适配层和 C# SDK。参考本地 Colyseus `8ddb8531` 和 Nakama `e33f5e72`。GameNetworkingSockets 提供 UDP 可靠消息、加密和连接层保活。

| 能力 | 补齐之前 | 现在的接口和验收 |
| --- | --- | --- |
| 延迟与时钟 | 单笔探针，RTT 超过发包周期时应答容易被覆盖 | 多笔在途探针分别计时，SDK 提供 RTT、抖动、丢失、最近回包时间。验证乱序、重复、应答过期和长 RTT |
| 本机状态预测 | 共享 C++ 位移，可靠动作提供待确认和拒绝通知 | `PredictionStepped` 提供新的固定 tick，`AuthorityUpdated` 提供已应用的快照和自定义记录。验证房间自定义状态通过真实 UDP 接入 |
| 本机回滚重演 | 位移恢复到权威 tick 再重演本机输入 | `RollbackBuffer<TState,TInput>` 接收任意确定性步进。本机位移复用同一实现。验证多字段状态、旧权威帧和输入历史淘汰 |
| 服务端回溯补偿 | 整数 tick 的 Actor 位置历史 | `Command.ViewedActor` 按远端插值端点重建位置，`RecordHistory` 读取通用离散记录。验证来晚或来自未来的采样、传送、显隐边界和席位重连 |
| 远端插值与纠偏 | 固定等待加 RTT 抖动调整，Actor 支持短外推 | `SnapshotTimeline<T>` 支持玩法值的乱序快照、插值区间和有界外推。缓冲器同时考虑快照到达间隔。验证门的角度、Actor 进出视野和缓冲恢复 |
| 心跳与断线 | GNS 负责连接超时，应用探针用来测时 | 有效房间流量独立保活，应用静默有独立断线原因。真实 GNS 链路测试保持传输层运行，停止房间消息后恢复同一席位 |
| 对局录制重放 | Go 录制完整输入和每个 tick 的输出摘要，严格检查文件结尾 | `ReplayPrefix` 验证最后一行只写了一部分的录制，`ReplayDivergence` 定位分歧。验证缺块、坏摘要、坏结尾和自定义玩法重演 |
| 压力与诊断 | 有可靠队列上限、过载隔离、真实 UDP 弱网和多房负载测试 | 房间指标增加心跳回应、回溯采样和回退计数。客户端可观察快照抖动、有效缓冲、纠偏和重演 tick 数 |

Colyseus 的重点对照为客户端 `Reconciler` 和 `SimReconciler`、`RoomClock`、`defineInput` 及 `Rewind`。Nakama 的重点对照为权威对局循环、队列和会话超时。客户端回滚重演权威帧之后的本地输入，命中回溯读取服务端过去的投影，对局录制在独立模拟实例中重演。

- [Colyseus 预测与回溯约定](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/PREDICTION.md)
- [Nakama 对局循环](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/match_handler.go) · [WebSocket 会话](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/session_ws.go)

## 其余差距

- Colyseus 可声明自定义逐步输入帧，并按消费序号确认。Astra 的持续移动使用最新方向，玩法的一次性输入使用可靠 `Action`。通用逐步输入队列和消费确认仍可补齐。
- Colyseus 提供按 Schema 字段绑定以及与运动模型配套的前推回溯。Astra 由玩法通过 `RollbackBuffer` 和 `SnapshotTimeline` 绑定自定义状态，回溯采样采用已发布的权威帧。
- 对局诊断从 tick 0 重演，录制写入与权威 tick 同步。检查点快进、跨规则版本重演和有界的后台录制仍需各自的实现。
- 当前验收环境为 Windows x64 本机回环及测试注入的劣化网络。真实跨地域延迟分布、多宿主持续容量和其他平台的 GNS 适配需要各自实测。

运行 `./server/test-network.ps1` 验证弱网、长 RTT、应用层静默和重连，运行 `python ./server/scripts/test_mysql.py --cluster --certified` 验证持久状态和跨节点的签名 UDP 握手。房间时序、数据边界和回溯参数见 [v1 网络协议](PROTOCOL.md)。
