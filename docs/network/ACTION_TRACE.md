# 实时战斗动作时序

用两席真实 Godot .NET 客户端进入同一场原生演练。攻击席通过游戏的键盘事件发起近战动作，观察席只观察权威表现。每次都核对本地起手、权威回执、观察席起手和同一个练习目标的血量下降。匹配使用同一房间 ID、epoch、Actor ID 和动作序号。

回环 UDP 夹具为两席各自保留一条到宿主的实际 GNS 路径。基线两向不加延迟。稳定档在攻击席的上行和下行各排队 60 ms。抖动丢包档在同样基础上分别加 ±20 ms 的逐包抖动，并以 3% 概率丢弃 UDP 数据报。每次种子随样本递增，报告记录实际丢包数和每个方向的转发延迟。观察席始终使用健康档。[Python 夹具](../../server/scripts/godot_attack_roundtrip.py) · [Godot 战斗场景](../../server/scripts/godot-attack-trace.gd)

## 怎样读每个阶段

| 计量 | 源与边界 |
| --- | --- |
| 输入至本地起手 | `input` 是 Godot 捕获到动作按下的时刻。`windup_requested` 是向表现层请求起手，`windup_drawn` 是 Godot 第一次执行该状态的 `_Draw`。无窗口测试以 60 FPS 为上限，测量到 CanvasItem 绘制提交。 |
| 客户端提交 | `queued` 记录 SDK 接收动作，`transport_accepted` 记录 GNS 接受发送。两者给出输入、动作队列和传输提交各自的耗时。 |
| 服务端动作 | `received` 到 `room_dequeued` 是 GNS 到房间取出请求的等待，后续分别记录模拟开始与结束、权威裁决、回执入队、GNS 接受回执。 |
| 回执与观察者 | 攻击席按同一序号收到 `receipt`，状态为已应用。`windup_authority_received` 记录权威起手抵达的时刻。观察席额外测收到起手到绘制提交的耗时。伤害另由两席看到目标血量下降验证。 |
| 传输剩余耗时 | 用攻击席的 GNS 接受到回执时长，减去服务端收到请求到 GNS 接受回执的时长。两个区间各在同一进程的单调时钟计算，所得包含双向网络、GNS 和操作系统调度。UDP 夹具实际插入的延迟及 SDK 平滑心跳 RTT 分别列出。 |

[Go 时间采样](../../server/platform/core/netcode/action_trace.go) · [C# 采样](../../client/game/ArenaCombatTrace.cs)

## 实测结果

Windows x64 本机回环共完成 15 个独立房间，每档 5 个。15 次本地起手都在输入所在帧绘制提交，并早于客户端把动作交给 GNS。两席均观测到同一练习目标掉血。下表为每档中位数，单位 ms。

| 攻击席链路 | 输入至本地起手 | 输入至权威回执 | 客户端 GNS 至回执 | 权威收包至 GNS 接受回执 | 传输剩余耗时 | SDK 心跳 RTT |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 基线 | 5.74 | 33.57 | 17.18 | 6.11 | 11.03 | 33.41 |
| 稳定双向各 60 ms | 5.68 | 166.85 | 150.43 | 4.13 | 134.69 | 150.01 |
| 抖动与丢包 | 5.39 | 183.74 | 167.08 | 12.08 | 159.24 | 183.33 |

稳定档实际中位插入延迟两向合计约 125 ms，抖动档约 126 ms。抖动档攻击席共经过 302 个数据报，其中 3 个下行报被丢弃。输入至回执最大值分别为 34.96、167.07、200.58 ms。三档观察席从收到权威起手到绘制提交的中位数在 1.00–1.08 ms。

Windows 本次采样中，Go 对模拟开始和结束读取到相同时间值，单次模拟落在该计时分辨率以内。这组样本覆盖单次攻击链路，满房持续战斗的容量与分位数另按负载场景测量。[混合工况](../server/LOAD_PROFILE.md)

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
