# 对局录制与回放

每份房间录制都保存初始状态、房间设置、规则标识、逐 tick 输入和输出摘要。`RoomOptions.Ruleset` 记录生成这场对局的玩法规则版本。它独立于网络协议 v1。例如 `farm/v1` 标识一套具体的农场规则。

在正式服务的启动 JSON 中设置 `"host": {"record_directory": "../out/replays"}` 后，新建房间会各自产生一份以房间和 epoch 命名的 JSONL 文件，可凭文件定位具体对局。目录相对于配置文件。默认关闭录制，启用后每房使用 64 步后台队列。磁盘持续跟不上时，该房停止录制，房间继续模拟。可用前缀校验读取最后一个完整 tick，运营指标 `recording_failed` 标记异常。目录占用随录制时长增长，由部署方设置归档和保留时间。玩家存档与资产走 PostgreSQL。

在仓库根目录运行以下命令。文件路径相对于 `server`，可以按指定顺序查看权威输出。默认校验整份录制。异常中止的文件加 `-allow-prefix`，工具会报告最后一个已验证的 tick。原生战斗需要对应规则的 DLL，可用 `-dll` 指定路径。

```powershell
go -C server run ./cmd/astra replay -file ./out/replays/room.jsonl
go -C server run ./cmd/astra replay -file ./out/replays/room.jsonl -ticks 8,0,3
```

## 版本与校验

录制要求提供 1 至 128 字节的规则标识。当前 `ReplayRulesets` 注册了演练 `arena/v1`、探索 `expedition/v1` 和共耕农场 `farm/v1`。工具根据文件头选择对应的 `WorldFactory`。缺失标识或当前没有注册该玩法时，验证立即失败。回放与网络协议当前均为 v1。

演练和探索的摘要包含角色公开的 Buff 状态。探索使用录制内的地图数据恢复九宫格 AOI，击倒事件的公开坐标与仅供服务端使用的贡献者数据分别计入摘要。[回放命令验收](../../server/cmd/astra/replay_test.go)

`rules.Verify(reader, observer, false)` 从初始状态模拟每个 tick，检查输出摘要和终止记录。`allowPrefix=true` 可读取异常中断的录制，并报告最后验证的 tick。两种读取方式都会报告完整行中的内容错误。摘要分歧返回 `ReplayDivergence`，包括 tick、预期摘要和实际摘要。

房间启用录制且使用动作前置钩子时，额外记录通过基础校验的原始载荷、拒绝或通过的决策，以及该 tick 的核对摘要。通过钩子的动作以最终载荷进入 `TickInput.Commands`，拒绝的动作不进入模拟。回放校验两者的对应关系，用已记录的最终命令重演权威输出，回调的外部观察不会被再次触发。 [动作钩子](../network/PROTOCOL.md#动作钩子)

## 定位某一个 tick

框架的回放、前缀校验和随机读取位于 [platform/core/netcode](../../server/platform/core/netcode/)。[正式命令](../../server/cmd/astra/replay.go) 注册项目的玩法工厂。查看现成的对局输出时，`BuildReplayViews` 可针对任何已注册的玩法验证整个录制，将逐 tick 的权威投影放入临时文件。随后使用 `FrameAt(tick)` 随机读取。调用方在使用后关闭缓存。

带区域索引的世界在 tick 0 记录完整区域种子及网格参数，后续 `Frame.RegionChanges` 保留当步的增量。要重建某时刻的整张对象表，需从种子依次应用变更，或从带索引的玩法检查点恢复。房间运行时，`Room.HistoricalRegion` 可以在回溯窗口内直接查询单条记录当时的值、所属空间和坐标。

定向房间事件的规范化收件范围、载荷与原始顺序也参与帧摘要。录像逐帧导出供受信人员使用，可包含仅发给单个玩家的载荷。客户端通过当前房间的收件人和可见性规则接收事件。[房间事件收件人](../network/PROTOCOL.md#房间事件收件人)

需要从某个 tick 起继续运行规则时，玩法可以实现 `ReplayCheckpointWorld` 的两个方法，保存和恢复决定下一次 `Step` 的全部内部状态。共耕农场保存成员和作物文档。框架同时保存该 tick 的权威投影、回溯历史窗口和下条输入的文件偏移。

```go
rules := netcode.ReplayRulesets{farm.ReplayRuleset: farm.NewWorld}
index, err := netcode.BuildReplayIndex(file, fileSize, rules, 300)
if err != nil {
    return err
}
return index.ReadRange(960, 990, renderFrame)
```

构建索引时会校验整场。示例在内存中每 300 tick 保存一个检查点，读取时从 tick 900 的检查点重演，向调用方返回 960 至 990 的帧。可以对同一个索引重复或并发读取。调用方保持源文件打开且内容稳定，单次读取会校验检查点之后每一步的输出。缩短检查点间隔可减少跳转后的计算量，内存占用随检查点数量及保存的世界大小增长。常规 TickInput 和历史查询在这些路径中保持相同语义。

原生演练 `arena/v1` 已接入此索引。检查点保存 C++ 战斗 tick、席位和 NPC、在途命中目标及冷却、属性与 Buff 实例、行为树节点和黑板。Go 同时保存回合计时、动作代次和席位配置。Windows 和 Linux 宿主都从原生库校验并恢复同一份检查点格式，再继续 `Step`。恢复时核对 SHA-256，并拒绝损坏、频率不匹配或席位不一致的数据。探索的逐 tick 回放依然可用。[原生检查点续跑回归](../../server/game/native/arena_checkpoint_test.go)

## 权威房间检查点

支持完整私有状态的普通房间可以用 `RoomOptions.Recovery` 启用 `Room.Checkpoint`。采集在房间循环完成一步之后运行，限 2 MiB，存储由上层协调。恢复要求同一房间 ID、规则、初始数据及运行频率。已入场席位通过原重连凭据恢复，检查点只保存其摘要。房间刻度、角色 ID、动作回执、移动及已消费输入序号和回溯历史保留。重连后发新的权威基线，尚在传输中的指令按原重连流程处理。未使用的入场票据需要重新申请。

恢复后可另起一份同 epoch 的录制，从原检查点的 tick 开始验证，继续使用 v1。录制起始块只保存模拟和历史数据以及摘要。房间席位标识和重连凭据不写入录制。索引、逐步验证和逐帧读取均以各录制的起始 tick 为准。区域记录、房间插件和外部世界状态尚未接入权威检查点。[房间快照测试](../../server/platform/core/netcode/room_checkpoint_test.go)

Windows 回归采集一场拥有两名玩家和活跃 Buff 的原生战斗，关停旧 UDP 端点，再以同一房间 ID 切到新 GNS 端点。两名玩家用各自原凭据重新进入，原角色 ID、Buff 到期 tick 和动作回执得到保留。该场景由测试显式协调两个端点。生产宿主仍按现有租约过期和重新分房流程运行。接入共享存储前须同时设计旧宿主隔离、账号准入检查、客户端重查端点，以及奖励意图与检查点的原子提交边界。[原生 GNS 回归](../../server/game/native/room_checkpoint_gns_windows_test.go)
