# 实时战斗动作时序

用两席真实 Godot .NET 客户端进入同一场原生演练。攻击席通过游戏的键盘事件发起近战动作，观察席只观察权威表现。每次都核对本地起手、权威回执、观察席起手和同一个练习目标的血量下降。匹配使用同一房间 ID、epoch、Actor ID 和动作序号。

回环 UDP 夹具为两席各自保留一条到宿主的实际 GNS 路径。基线两向不加延迟。稳定档在攻击席的上行和下行各排队 60 ms。抖动丢包档在同样基础上加 ±20 ms 的逐包抖动，以 3% 概率丢弃 UDP 数据报，并固定丢弃两席就绪后的首个攻击席下行包。每次种子随样本递增，报告记录实际丢包数和每个方向的转发延迟。观察席始终使用健康档。[Python 夹具](../../server/scripts/godot_attack_roundtrip.py) · [Godot 战斗场景](../../server/scripts/godot-attack-trace.gd)

## 本地动作和权威纠偏

- 技能就绪时，本机近战立即起手并按同步的前摇步数挥击。普通射击立即画本地箭，蓄力投射物先显示蓄力，再按技能时序预测放出。权威投射物按施放者和动作序号接替预测轨迹，位置差随呈现平滑消退。共享战斗属性、角色位置和死亡状态随服务端快照校正。[本机近战](../../client/game/ArenaClient.CombatPrediction.cs) · [投射物接替](../../client/game/ProjectileDisplay.cs)
- 本机看到活着的目标、距离和已加载的碰撞满足条件时，可以先画一次暂定命中。近战使用快照中的有效攻击力、范围和前摇步数。投射物使用地图下发的技能参数。回执和效果用动作序号配对，完成或撤回暂定反馈。每次挥击只播放一次。重演已提交输入也沿用原序号。[估计规则](../../client/network/Astra.Network/CombatPreview.cs) · [预测输出协议](PROTOCOL.md#配对预测实体与表现事件)
- 近战和投射物技能支持 150 ms 的输入缓冲。快到冷却结束时，客户端可以提交按键，预计就绪时再播放起手。服务端从收包时开始算等待窗口，到权威就绪 tick 再执行。保持原动作序号，实际执行后再回执。普通投射物可以有多支同时等待各自的回执。[本地射击与回执](../../client/game/ArenaClient.Projectiles.cs) · [房间动作缓冲](PROTOCOL.md#动作缓冲)
- 暂定致命一击可以立即显示一个个人掉落光标。按拾取时隐藏光标，在本地背包显示待确认的物品，同时向权威宿主提交拾取意图。宿主从同一个已完成 tick 读取玩家和守卫的位置，检查生命、交互距离与遮挡，并保存首次受理的站位。同一个请求键重试会沿用原站位。已授权的真实掉落按角色、登录会话、房间、epoch、守卫 ID 与短击倒时间窗配对。结算时从保存的站位到最终掉落位置检查领取距离、固定墙体和当前已提交的门状态。意图保留八秒，期间玩家可继续走动。物品在正式领取回执后进入可用库存。意图未确认的掉落继续按普通拾取处理。[预测拾取](../../client/game/ArenaClient.LootPrediction.cs) · [宿主裁决](../../server/game/exploration_pickup_intent.go) · [个人掉落与存档](../server/PLAYER_WORLDS.md#关键遭遇和个人掉落)

远征跨区回归在最后一击和长弓发射时给发起席的真实 GNS 连接各加 200 ms 上行延迟。它核对提前拾取即时隐藏光标，并在锁住 PostgreSQL 掉落表期间打开背包，确认物品出现在待确认区，可交易列表仍为空。玩家走出原领取距离后允许持久掉落入库。两席各领取一次奖励，发起者可在确认后消耗材料。长弓验证先绘制本机箭，再由唯一一支权威箭接替。[Godot 远征场景](../../server/game/native/testdata/godot-seam-player.gd) · [PostgreSQL 验收入口](../../server/game/native/expedition_seam_windows_test.go)

## 怎样读每个阶段

| 计量 | 源与边界 |
| --- | --- |
| 输入至本地起手 | `input` 是 Godot 捕获到动作按下的时刻。`windup_requested` 是向表现层请求起手，`windup_drawn` 是 Godot 第一次执行该状态的 `_Draw`。无窗口测试以 60 FPS 为上限，测量到 CanvasItem 绘制提交。 |
| 挥击与命中 | `strike_presented` 标记攻击席本地播放挥击，`impact_authority_received` 标记该席收到同一次攻击的命中或未命中效果。延迟档要求本地预测的挥击早于权威效果。 |
| 客户端提交 | `queued` 记录 SDK 接收动作，`transport_accepted` 记录 GNS 接受发送。两者给出输入、动作队列和传输提交各自的耗时。 |
| 服务端动作 | `received` 到 `room_dequeued` 是 GNS 到房间取出请求的等待，后续分别记录模拟开始与结束、权威裁决、回执入队、GNS 接受回执。 |
| 回执与观察者 | 攻击席按同一序号收到 `receipt`，状态为已应用。`windup_authority_received` 记录权威起手抵达的时刻。观察席额外测收到起手到绘制提交的耗时。伤害另由两席看到目标血量下降验证。 |
| 传输剩余耗时 | 用攻击席的 GNS 接受到回执时长，减去服务端收到请求到 GNS 接受回执的时长。两个区间各在同一进程的单调时钟计算，所得包含双向网络、GNS 和操作系统调度。UDP 夹具实际插入的延迟及 SDK 平滑心跳 RTT 分别列出。 |

[Go 时间采样](../../server/platform/core/netcode/action_trace.go) · [C# 采样](../../client/game/ArenaCombatTrace.cs)

## 实测结果

Windows x64 本机回环共完成 15 个独立房间，每档 5 个。15 次本地起手都在输入所在帧绘制提交，并早于客户端把动作交给 GNS。两席均观测到同一练习目标掉血。下表各区间分别取该档的中位数，单位 ms。

| 攻击席链路 | 输入至本地起手 | 输入至权威回执 | 客户端 GNS 至回执 | 权威收包至 GNS 接受回执 | 传输剩余耗时 | SDK 心跳 RTT |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 基线 | 5.54 | 33.68 | 17.15 | 11.72 | 5.44 | 34.46 |
| 稳定双向各 60 ms | 5.43 | 167.18 | 150.76 | 14.32 | 138.66 | 166.67 |
| 抖动与丢包 | 5.47 | 150.49 | 134.05 | 15.76 | 129.81 | 166.64 |

稳定档实际中位插入延迟两向合计约 125 ms，抖动档约 126 ms。抖动档攻击席收到 288 个待转发数据报，夹具丢弃其中 8 个，上行 2 个、下行 6 个。5 个房间各有一次就绪后的固定下行丢包。输入至回执最大值分别为 33.77、183.69、167.43 ms。三档观察席从收到权威起手到绘制提交的中位数在 1.02–1.09 ms。抖动档的 SDK 心跳 RTT 中位数来自 4 个有效样本。单独运行一个抖动丢包样本也通过，实际丢弃就绪后的一个下行包。

客户端从输入到 GNS 接受发送的中位数约为 16.4–16.5 ms。服务器从收包到房间取出动作的中位数为 10.26、12.73、13.84 ms。Windows `QueryPerformanceCounter` 采样显示三档 `World.Step` 的中位数分别为 0.023、0.015、0.016 ms，15 次采样的范围为 0.013–0.054 ms。这个区间覆盖该 tick 的 Go 玩法入口和 C++ 模拟。这组样本覆盖单次攻击链路，满房持续战斗的容量与分位数另按负载场景测量。[Windows 性能计数器](https://learn.microsoft.com/en-us/windows/win32/api/profileapi/nf-profileapi-queryperformancecounter) · [计时实现](../../server/platform/core/netcode/action_clock_windows.go) · [混合工况](../server/LOAD_PROFILE.md)

接入本地挥击后，双向各延迟 60 ms 的独立样本在输入后 116.06 ms 播放挥击，265.66 ms 收到权威命中。抖动丢包档的独立样本分别为 116.48 ms 和 250.17 ms。两次观察席都收到同一次命中并看到目标血量下降。

## 复现

从仓库根目录运行下面的命令。需要 Windows x64、Godot 4.7 .NET、已构建的原生桥和可运行 PostgreSQL 容器的 Docker。`--case` 可只选某一档，`--samples` 控制每档独立房间数。报告保留逐动作时序和各方向 UDP 统计。起手、回执、跨席伤害或必需阶段缺失时，命令返回失败，并在报告中保留已采集的样本。

```powershell
python -B -u server/scripts/godot_attack_roundtrip.py `
  --godot C:/public/Godot_v472/Godot_v4.7.2-stable_mono_win64_console.exe `
  --native server/out/bridge/Release/astra_native.dll `
  --wsl-distro Ubuntu-24.04 --samples 5 `
  --output "$env:TEMP/astra-godot-attack-roundtrip.json"
```

单独调试时，正式宿主用启动 JSON 的 `host.combat_trace_file`，本地 `arena` 命令使用 `-combat-trace`，Godot 命令在 `--` 后传入 `--combat-trace=<absolute-path>`。每个进程使用新的文件路径，双方以 JSONL 输出事件。客户端在场景正常退出时写出收集到的事件。
