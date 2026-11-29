# 实时网络功能差距与验收

本清单覆盖 Go 房间库、GameNetworkingSockets 适配层和 C# SDK。参考本地 Colyseus `8ddb8531` 和 Nakama `e33f5e72`。GameNetworkingSockets 提供 UDP 可靠消息、加密和连接层保活。

| 能力 | 补齐之前 | 现在的接口和验收 |
| --- | --- | --- |
| 延迟与时钟 | 单笔探针，RTT 超过发包周期时应答容易被覆盖 | 多笔在途探针分别计时，SDK 提供 RTT、抖动、丢失、最近回包时间。验证乱序、重复、应答过期和长 RTT |
| 本机状态预测与输入确认 | 共享 C++ 位移，移动取最新方向，可靠动作提供待确认和拒绝通知 | 每席位还有独立的逐步输入通道，SDK 重发未确认帧。服务端按序消费，快照与可靠字段更新分别携带各自对应的消费序号。真实 UDP 验证积压、同一席位重连和按确认序号重演自定义机关 |
| 本机回滚重演 | 位移恢复到权威 tick 再重演本机输入 | `RollbackBuffer<TState,TInput>` 接收任意确定性步进。本机位移复用同一实现。验证多字段状态、旧权威帧和输入历史淘汰 |
| 预测实体与表现事件 | 已有逐输入预测、回滚及动作结果 | C# 按权威输入来源复用预测实体的表现句柄，同一表现事件在本地预测和权威确认时去重。真实 GNS 验证回执两种到达顺序、同序号的玩家与输入流隔离、回滚、拒绝和原席重连。[协议](PROTOCOL.md#配对预测实体与表现事件) · [联测](../../server/game/native/prediction_udp_windows_test.go) |
| 服务端回溯补偿 | 整数 tick 的 Actor 位置历史 | `Command.ViewedActor` 按远端插值端点或两个端点的短时匀速外推重建位置，核对本次连接的基线、快照周期、历史窗口和允许的外推时长。`RecordHistory` 提供离散记录历史。测试覆盖未来采样、传送、显隐和席位重连 |
| 远端插值与纠偏 | 固定等待加 RTT 抖动调整，Actor 支持短外推 | `SnapshotTimeline<T>` 支持玩法值的乱序快照、插值区间和有界外推。缓冲器同时考虑快照到达间隔。验证门的角度、Actor 进出视野和缓冲恢复 |
| 大型角色快照 | 固定版本的 GNS 会把超过 16,500 字节的不可靠发送转成可靠消息 | 快照逐片保持不可靠发送，收齐后原子应用。双席真实 GNS 验证单个角色就超过阈值、故意丢片、乱序去重、动作回执、跨区移除与重连。[协议](PROTOCOL.md#大型角色快照) · [联测](../../server/game/native/large_snapshot_udp_windows_test.go) |
| 心跳与断线 | GNS 负责连接超时，应用探针用来测时 | 有效房间流量独立保活，应用静默有独立断线原因。真实 GNS 链路测试保持传输层运行，停止房间消息后恢复同一席位 |
| 状态声明和字段同步 | 按记录 ID 发送变化，可自定义可见性 | Go 与 C# 消费同一份字段声明。入房检查类型，允许服务端增加字段。SDK 用已确认字段驱动本地重演和渲染插值。真实 UDP 测试覆盖门的角度、开关、使用次数和可选文字。[字段协议](STATE_SCHEMA.md) |
| 对局录制重放 | 从初始状态逐 tick 重演与校验 | 正式宿主可逐房后台录制。工具按录制的规则版本选择模拟、定位分歧并支持乱序读帧。农场还可恢复内部检查点并继续模拟。测试覆盖异常中断、慢磁盘队列、多个规则版本和检查点恢复。[回放说明](../server/REPLAY.md) |
| 压力与诊断 | 有可靠队列上限、过载隔离、真实 UDP 弱网和多房负载测试 | 房间指标增加心跳回应、回溯采样和回退计数。客户端可观察快照抖动、有效缓冲、纠偏和重演 tick 数 |
| 逐席发送与原生分流 | Go 优先提交控制消息，原生 GNS 在一条可靠流交付 | 逐席字节额度、原生队列保留及独立可靠 lane。真实 UDP 对照验证丢包下动作回执可以先于状态恢复，状态及依赖事件保持完整。[验收记录](SEND_SCHEDULING.md#验收) |

Colyseus 的重点对照为客户端 `Reconciler` 和 `SimReconciler`、`RoomClock`、`defineInput` 及 `Rewind`。Nakama 的重点对照为权威对局循环、队列和会话超时。客户端回滚重演权威帧之后的本地输入，命中回溯读取服务端过去的投影，对局录制在独立模拟实例中重演。

- [Colyseus 预测与回溯约定](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/PREDICTION.md)
- [Nakama 对局循环](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/match_handler.go) · [WebSocket 会话](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/session_ws.go)

### SDK 应用消息流量

C# 的 `GameClient.ApplicationTraffic` 分别返回收发方向、可靠和不可靠通道的消息数和字节数。在驱动 `Update()` 的同一循环读取。计数从创建客户端开始，经过断开、重连及重新 `Connect()` 继续累加。比较前后两次读数即可得到所选时间段的流量。

发送量以 GNS 接受的消息为准。接收量以原生接口交给 SDK 的完整应用消息为准，在解析和应用房间状态前计数。快照的每个应用层分片分别计数。字节包含序列化后的 Astra 消息，GNS 或 UDP 包头及 GNS 内部重传不计入。 [SDK 接口](../../client/network/Astra.Network/ApplicationTraffic.cs)

## 已知边界与验收方法

| 场景 | 当前边界 | 怎样验证 |
| --- | --- | --- |
| 高并发匹配 | 同库宿主按玩法取得 PostgreSQL 会话锁来搜索候选和分配房间。入队、队伍成员维护等短事务仍复用共享协调锁。同一热门玩法需要独立压测 | 从多宿主并发排队并取消，分别记录同一模式与不同模式的等待 p95/p99、入队成功率和 PostgreSQL 锁等待 |
| 大厅实时订阅 | Redis 可用时按主题唤醒，默认合并 25 ms 内的相邻唤醒，约每 3 秒从 PostgreSQL 对账。Redis 关闭或断连时，宿主回退到 750 ms 轮询。数据库查询和网络传输仍计入可见延迟 | 分别增加订阅连接数和不同主题数，记录 Redis 正常及回退时的可见延迟和 PostgreSQL 每秒查询量 |
| 宿主异常退出 | 断线重连可恢复存活房间的原席。启用演练检查点时，另一宿主可从最近检查点接管房间和席位。远征宿主退出后，可用持久化角色从安全点重新进入 | 已强停正式宿主，验证两个演练客户端续接战斗，以及远征旧票失效与原角色安全重入。[演练](../../server/game/native/managed_authority_failover_windows_test.go) · [远征](../../server/game/native/portal_failover_windows_test.go) |
| 扩展玩法 | 已声明的标量字段按字段传输，集合和嵌套值需由玩法拆分成有稳定 ID 的记录。命中回溯支持位置插值与匀速外推。投射物曲线、加速等模型仍需玩法定义 | 为具体技能准备已知轨迹的输入录制，对照客户端呈现位置、服务端取样位置和命中判定 |
| 公网与平台 | 现有原生桥、打包与弱网验收面向 Windows x64。多房测试在单机回环运行，模拟丢包、延迟和抖动 | 在目标 OS、不同地域和机器上持续压测，记录端到端延迟、丢包、CPU、内存、带宽及步进超时 |

运行 `./server/scripts/test-network.ps1` 验证弱网、长 RTT、应用层静默和重连，运行 `python -u ./server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --cluster --certified` 验证持久状态和跨节点的签名 UDP 握手。房间时序、数据边界和回溯参数见 [v1 网络协议](PROTOCOL.md)。

自动重连回归同时注入应用消息静默和真实 UDP 完全断流。测试核对原 Actor 和 epoch、未确认动作的回执、逾期指令、输入续号、主动取消、席位过期、重试上限和已经被其他连接接管的席位。`--godot` 另外通过本机 UDP 转发测试客户端恢复界面和取消按钮。[SDK 策略](PROTOCOL.md#自动重连原席位) · [真实 UDP 回归](../../server/game/native/reconnect_udp_windows_test.go)

## 同房双席物理弱网验收

同一场真实 Godot 近战的按键、起手绘制、排队、模拟步和权威回执另见[实战动作计时](ACTION_TRACE.md)。该验收用独立的受控 UDP 测试环境测量上下行影响。

`./server/scripts/test-network.ps1` 包含 `TestManagedDegradedLinkUDP`。两个 C# SDK 客户端通过 GNS 进入同一房间和同一 AOI。一席直连，另一席通过 Windows x64 本机的 UDP 转发套接字。房间以 60 Hz 模拟、5 Hz 发布快照。每份常规快照约 38 KB，包含一个有 2,400 个状态的角色，由 GNS 接收三个不可靠应用消息。客户端逐一校验全部状态，只应用完整快照。[双席用例](../../server/game/native/degraded_link_udp_windows_test.go) · [C# 断言](../../client/network/Astra.Network.Tests/DegradedLinkChecks.cs)

转发器仅影响弱网席下行。常态弱网阶段在 35 ms 基准延迟上加入 ±15 ms 的固定序列抖动，每五个数据报丢弃一个，选择部分存活包再延迟 85 ms 以制造乱序。先确认恢复一份新快照，再做两次全量下行断流。健康席在各阶段继续移动、应用快照并收到输入确认。[转发和计数](../../server/game/native/degraded_link_relay_windows_test.go)

| 场景 | Windows 本机连续五轮的记录 |
| --- | --- |
| 延迟、抖动、丢包和乱序 | 转发器收到 116–128 个 UDP 数据报，丢弃 23–25 个，实际转发时有 64–70 个包落在后续包之后。弱网席该阶段应用 0–1 份完整快照，缺片时保留上一份完整视图。 |
| 短断流 | 约 0.6 秒，丢弃约 100 个数据报。原连接恢复后，普通可靠事件和依赖记录的可靠事件各到达一次。后一项在对应记录提交后交给调用方，断流中排队的输入也获得确认。 |
| 长断流 | 约 3 秒，丢弃约 500 个数据报。SDK 因房间消息静默开始自动恢复，五轮均在第三次尝试接回原席、房间代次和续接令牌。重新收到完整记录和角色状态，随后获得新的输入确认。断流期间未收到的实时事件没有补播。 |
| 健康席 | 每轮应用 58–60 份完整快照，同一连接上相邻快照最大相差 12 个模拟 tick（200 ms，与配置的发布周期相同）。 |

转发器的包数和字节数以 UDP 套接字收到的载荷为准。服务端另记录 GNS 接受的可靠和不可靠应用消息，验证每类事件对每席只入队一次、依赖记录的事件遵循发送顺序，以及重连后重新发布完整状态。GNS 内部的重传次数没有逐包归因。以上结果适用于该回环负载和网络配置，公网延迟与容量需另测。[GNS 入口观察](../../server/game/native/degraded_link_observer_windows_test.go)

## 同房双人跨区追击

在 Windows x64 运行下列命令。用例启动正式 `astra.exe`、真实 PostgreSQL 和两个使用原生 GNS 的 C# SDK 客户端，在临时 v1 林地图上使用默认 8,000 单位区块及九宫格订阅。两人先后从西向东走过 X = 8,000。每次过界都会按各席位置切换边缘区块的标记。两人在追击和近战期间一直使用原房间、epoch、Actor ID 和运动代次，每份权威快照都保留队友和同一只守卫，直到守卫在东边被击倒。

两席各有过界前、过界途中和过界后的近战命令与对应回执。每个固定步输入批次都确认消费到最后一条，其中一批横跨两侧。两人看到同一击倒位置，分别领取个人掉落并重试。PostgreSQL 验证房间只有两条掉落和两条拾取资产流水。临时地图上的门只作为 AOI 标记，整个用例没有发生传送。 [联测入口](../../server/game/native/expedition_seam_windows_test.go) · [C# 断言](../../client/network/Astra.Network.Tests/ExpeditionSeamChecks.cs)

```powershell
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --client -- ./game/native -run '^TestPostgresExpeditionPursuitAcrossOneRoomSeam$' -v
```

同一地图另有双 Godot 场景验收。两个独立 Godot .NET 进程通过大厅登录及加入同一房间，依次使用移动输入过界，并通过近战和拾取按钮完成战斗。测试用观察器只编入临时项目，从场景实际使用的 GameClient 核对原 epoch、角色、守卫、当前 AOI 和近战回执。两边的场景分别显示经验 100，PostgreSQL 仍只结算两份个人掉落。[Godot 双进程脚本](../../server/scripts/godot_expedition_seam.py)

```powershell
$env:ASTRA_TEST_GODOT_EXE = 'C:/public/Godot_v472/Godot_v4.7.2-stable_mono_win64_console.exe'
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 -- ./game/native -run '^TestPostgresGodotExpeditionPursuitAcrossOneRoomSeam$' -v
```

## 八人探索与可见字段容量

在仓库根目录运行以下命令。第一项通过 Docker 启动临时 PostgreSQL 数据库，并运行两个正式服务进程。C# SDK 先经 HTTP 组队匹配，再用八张独立票据通过真实 UDP 进入同一张默认林地地图。首次构建原生 DLL 可运行 `python ./server/scripts/setup.py`。第二项用 Go 房间的收发队列独立测量字段发布成本，第三项测量内存中的匹配耗时。[服务端构建环境](../server/README.md)

```powershell
python -u ./server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --expedition-soak 90 -- github.com/kiroeko/astra-wanderer/server/platform/backend
go -C server/platform test ./core/netcode -run '^TestThirteenthTenFieldDeviceUpdatesVisibleSeat$' -bench '^BenchmarkRoomFieldPublicationEightSeats$' -benchmem -benchtime 2s -count 3
go -C server/platform test ./backend -run '^$' -bench '^BenchmarkChooseMatch1024$' -benchmem -count 3
```

匹配按四人队 A、单人 B、四人队 C 的顺序入队，都要求八人满员。验收要求 A 与 C 进入同一房间，B 仍可查到自己的排队状态并正常取消。旧版 `763bda2` 在真实 HTTP、MySQL 环境下连续排队十秒仍凑不成局，单独撤销 B 就能开局。

探索用例保持默认林地和守卫。为让八个人都能打中第一个守卫，测试角色使用 8,000 生命上限、1 点攻击力、1,000 单位攻击距离和每步 80 单位移速。等八个人各命中一次，客户端才放开连续攻击。击倒后每人领取自己的掉落并重试，最终各持有一个 `forest-mark` 及 100 经验。在线期间检查八份 PostgreSQL 位置存档。一个席位断线 1.3 秒时逐人检查另外七席的移动与确认，随后验证重连者恢复了原角色与房间代次。另一人经传送门进入石室再返回。最后全员退出房间并从另一宿主登录，逐人核对最终位置、物品和经验。验收客户端通过 C# SDK 在本机回环运行。

2026-11-28 使用 MySQL 的一轮验收持续 90.61 秒。配置为 60 Hz 模拟、30 Hz 移动和 20 Hz 快照。八席共应用 14,466 个快照，每席 1,785–1,812 个，移动确认序号累计推进 21,518，收到本角色造成伤害的命中事件 100 个。SDK 在收到心跳回应时采样平滑 RTT，721 个样本的 p50 为 19.60 ms、p95 为 22.83 ms。林地房间记录 5,462 个模拟步，峰值 9.29 ms，超过单步预算和输入队列丢弃均为零。林地、石室共采集 7,377 个步进耗时样本，p99 所在直方图区间的上界为 0.05 ms。该直方图计量服务端步进耗时，RTT 包含客户端和服务端收发调度。

2026-11-29 使用 PostgreSQL 和 Redis 重跑，八人对局持续 90.61 秒，快照共 14,474 个，移动确认序号累计推进 21,708。727 个平滑 RTT 样本的 p95 为 19.01 ms。林地和石室共 7,365 次步进，p99 所在直方图区间上界为 0.05 ms，两房均未超步进预算或丢弃输入。核对了八人个人掉落及重复领取、同席续接、石室往返和跨宿主重新登录后读取最终存档。结果来自 Windows 单机回环。

第三项基准计时从已有的 1,024 张内存票中为八人房选出一组。在 i9-13900K 上，三次测量中，能立即凑满的队列每轮用时 29–33 µs，清一色三人队且要求八人满员的队列用时 36–47 µs。刻意构造两两之间存在大量互斥数值条件的队列用时 43.6–45.3 ms。HTTP、数据库读写和宿主间的锁等待另计。

非空间字段基准让八个席位观察同一个 128 条记录的世界，每 tick 改一个字段，收发队列在内存中排空。另一个回归用例在 12 个十字段机关旁边新增第 13 个机关。订阅者收到新增的十个字段，其他席位继续运行。

### 大地图区域同步验收

真实 UDP 用例 `TestManagedNineCellNeighborhoodUDP` 用 Go 房间和 64 个 C# SDK 客户端验证默认探索九宫格。56 席位于同一热点，另外有两席观测格边、两席在远区、四席在同坐标的另一个独立空间。每个区块含 32 个状态键。一次验收覆盖以下行为。

| 场景 | 实际检查 |
| --- | --- |
| 热点同时更新 | 每个席位订阅 288 个键。10 次更新共核对 5,760 条事件，事件键和状态键均对应同一来源 tick 的九格范围。快照逐项核对可见角色 ID。 |
| 反复越线 | 横纵方向合计 8 次。每次只增加 96 个键并移除 96 个键，重叠六格的 192 个键未重发，SDK 也保留原数据引用。边线两侧玩家的角色可见集合同步变化。 |
| 远距传送及切换空间 | 三次无交集切换覆盖远区、同坐标的独立空间和返程，当前状态完整到达，过去的区域事件没有补播。 |

使用 `./server/scripts/test-network.ps1` 复现。以下基准另测服务器生成补丁的 CPU 和分配成本。八席反复横跨同一格线，每席每 tick 实际编码三增三删。在本机 i9-13900K，公共交集含 6,144 个静态字段时，优化前每 tick 为 4.90–5.97 ms、约 12.78 MB，优化后为 15.1–17.7 µs、约 10.7 KB。如果九个格子每 tick 各改一个字段，八席均收到这些变化，同一密集数据规模的校验、写入、历史和编码为 179–214 µs/tick。上述数值不含原生玩法模拟、网络传输和公网抖动。

```powershell
go -C server/platform test ./core/netcode -run '^$' -bench '^BenchmarkEightSeats(CrossNineCellBoundary|NineActiveCells)$' -benchmem -benchtime=300ms -count=3
```

地图预算回归 `TestMapResidentBudgetExceedsOneSeatWorkingSet` 创建 700 个区域、70,000 个字段，配置地图常驻预算为 70,000 条、64 MiB。测试直接向 Go 房间入场，新玩家只收到本格的 100 个字段，同一房间的录制也能重演。它验证了地图容量可以独立高于一个客户端的完整视图容量。

在 Windows x64 执行 `./server/scripts/test-network.ps1`。其中 `TestManagedRegionalDoorsUDP` 通过真实 GameNetworkingSockets 和两个 C# SDK 客户端，验证 64 个区域、5,120 扇门、20,480 个字段。在此测试中玩家仅订阅本格，每格 80 扇门、320 个字段。测试将实际发出的记录键与其来源 tick 的权威玩家坐标逐包比对。`TestExpeditionEightPlayersAndVisibilityOverUDP` 把 5,000 扇传送门放进正式 C++ 探索房使用的地图，在两个出生点接入八个客户端。35 ms 模拟延迟、15 ms 抖动和 5% 丢包下，每个席位的入场记录仅包含其附近的一扇门。运行 `python -u ./server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --cluster` 还可验证正式客户端寻门、进入石室和返回。

分包验收将可靠发送队列压到六个消息槽。在首次基线中途故意暂停传输，SDK 超时并重连到原席位。随后在一名玩家跨区接收分包期间让另一人打开本地的门。SDK 先保留完整旧视图，切换到完整新视图后继续追上最新门状态。阻塞可靠分包期间，移动快照仍然送达。附近的玩家能收到开门音效，远处的玩家、后来进入者和重连者不会收到过去的音效。区外操作被拒。连续五轮的每轮均包含一次中断和五组完成的多包更新，最多六包，最大实测应用消息为 24,029 字节。

运行 `go -C server/platform test ./core/netcode -run '^$' -bench '^BenchmarkRegionalPublicationEightDistantSeats$' -benchmem -benchtime=500ms -count=3` 可单独测区域索引和八席发布的 CPU 成本。每席看到 256 个区域字段，另一个区域每 tick 修改一个字段。没有自定义可见性回调时，房间复用静止玩家的附近字段列表，远区更新不会给这些席位发补丁。在 i9-13900K 上全图 2,304 个字段与 32,768 个字段分别测得每 tick 约 9–11 µs、9–12 µs（三次测量）。基准使用内存队列，实际网络传输由上面的 UDP 验收覆盖。
