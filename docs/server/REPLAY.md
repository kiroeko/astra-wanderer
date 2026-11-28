# 对局录制与回放

每份房间录制都保存初始状态、房间设置、规则标识、逐 tick 输入和输出摘要。`RoomOptions.Ruleset` 记录生成这场对局的玩法规则版本。它独立于网络协议 v1。例如 `farm/v1` 标识一套具体的农场规则。

在正式服务的启动 JSON 中设置 `"host": {"record_directory": "../out/replays"}` 后，新建房间会各自产生一份以房间和 epoch 命名的 JSONL 文件，可凭文件定位具体对局。目录相对于配置文件。默认关闭录制，启用后每房使用 64 步后台队列。磁盘持续跟不上时，该房停止录制，房间继续模拟。可用前缀校验读取最后一个完整 tick，运营指标 `recording_failed` 标记异常。目录占用随录制时长增长，由部署方设置归档和保留时间。玩家存档与资产走 MySQL。

在 `server` 目录运行以下命令，可以按指定顺序查看权威输出。默认校验整份录制。异常中止的文件加 `-allow-prefix`，工具会报告最后一个已验证的 tick。原生战斗需要对应规则的 DLL，可用 `-dll` 指定路径。

```powershell
go run ./cmd/astra replay -file ./out/replays/room.jsonl
go run ./cmd/astra replay -file ./out/replays/room.jsonl -ticks 8,0,3
```

## 版本与校验

服务端工具通过 `ReplayRulesets` 将规则标识映射到可执行的 `WorldFactory`。发布会改变模拟结果的新规则时，给它一个新的规则标识，并为历史录制保留旧实现。缺少对应规则时，验证器返回录制中的标识。对早期没有标识的文件，可以在注册表中给空字符串显式指定匹配的工厂。

当前演练与林地分别录成 `arena/public-status/v1`、`expedition/public-status/v1`。两者的摘要包含玩法公开的角色状态，林地击倒事件还将公开坐标和内部贡献者分别计入摘要。回放工具根据文件头自动选择规则。旧 `arena/v1` 和 `expedition/v1` 使用当时的帧表示，重现省略增益字段的角色及在同一字段中依次编码位置、贡献者的击倒事件。未标注规则的早期录制默认按 `arena/v1` 校验，林地文件可显式传 `-legacy-ruleset expedition/v1`。战斗回放文件和网络协议的格式版本仍为 1。[原始录制摘要回归](../../server/cmd/astra/replay_windows_test.go)

`rules.Verify(reader, observer, false)` 从初始状态模拟每个 tick，检查输出摘要和终止记录。`allowPrefix=true` 可读取异常中断的录制，并报告最后验证的 tick。两种读取方式都会报告完整行中的内容错误。摘要分歧返回 `ReplayDivergence`，包括 tick、预期摘要和实际摘要。

## 定位某一个 tick

查看现成的对局输出时，`BuildReplayViews` 可针对任何已注册的玩法验证整个录制，将逐 tick 的权威投影放入临时文件。随后使用 `FrameAt(tick)` 随机读取。调用方在使用后关闭缓存。

带区域索引的世界在 tick 0 记录完整区域种子及网格参数，后续 `Frame.RegionChanges` 保留当步的增量。要重建某时刻的整张对象表，需从种子依次应用变更，或从带索引的玩法检查点恢复。房间运行时，`Room.HistoricalRegion` 可以在回溯窗口内直接查询单条记录当时的值、所属空间和坐标。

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

C++ 战斗和探索已支持逐 tick 校验与权威输出随机读取。要在历史 tick 接着运行原生世界，还需要保存其 EnTT 内部状态，包括行为树节点、Buff 计时及在途动作。规则版本对应的旧代码或 DLL 也需要随发行归档。
