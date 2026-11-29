# 用真实客户端测试房间玩法

`Astra.Network.Tests` 中的 `RoomTestClient` 用生产 C# SDK 加入已经发票的房间。它在等待条件期间持续调用 `GameClient.Update()`，因此可以从玩家端验证异步发生的事，例如指定攻击的回执、某个权威快照中出现的状态、农田记录变更。每次等待都有独立超时，也接受调用方的取消令牌。[共享夹具](../../client/network/Astra.Network.Tests/RoomTestClient.cs) · [竞技场和农场用例](../../client/network/Astra.Network.Tests/RoomFixtureChecks.cs)

## 运行

对用于测试的宿主运行以下命令。需要 PostgreSQL、可注册的账号入口、`vanguard` 模板和已启用的 `arena`、`farm` 模式。`astra_native.dll` 需要与编译好的测试 DLL 放在同一目录。

```powershell
dotnet client/network/Astra.Network.Tests/bin/Release/net8.0/Astra.Network.Tests.dll room-fixture http://127.0.0.1:8080
```

用例注册独立账号和角色，建两个不在公开目录中列出的房间，最后通过房主 API 关房。农场种植会写 PostgreSQL，适合使用一次性测试数据库。夹具依据准入结果选择直连或凭证模式。测试运行器负责准备原生库、HTTP 宿主和数据库。[SDK 准入与凭证](../../client/network/Astra.Network/BackendClient.Udp.cs)

## 等待条件

| 调用 | 成功条件 |
| --- | --- |
| `ConnectAsync(api, grant, timeout, stop)` | 收到角色快照基线，同时记录基线已完整提交。延后分片的记录须等最后一个分片。 |
| `NextSnapshotAsync(stop)` | 客户端已应用的权威快照 tick 大于调用时的 tick。快照频率低于模拟频率时，返回的 tick 可以跳过多个服务端步。 |
| `QueueAction(kind, payload)`、`WaitForReceiptAsync(sequence, stop)` | 获得该序号的权威结果，具体应用、拒绝等结果由玩法用例断言。夹具在每次更新后保存待领取的回执，可反序等待。 |
| `WaitForLocalActorAsync(description, predicate, atOrAfter, stop)` | 指定 tick 或以后的权威快照里，本席角色满足条件。 |
| `ObserveRecord(key)`、`WaitForRecordChangeAsync(previous, predicate, stop)` | 在动作前捕获指定键的内容和记录 tick，等待同一 epoch 内更晚的完整提交。只有该键值发生变化且满足条件才成功。新增、修改、删除都可表达，删除时传给条件的是 `null`。 |

例如，在农场测试中先观察地块，再发起种植。HTTP 收据证明持久写入已完成，后面的等待证明玩家已收到同一地块的新内容。

```csharp
using var client = await RoomTestClient.ConnectAsync(api, grant, TimeSpan.FromSeconds(6), stop);
var plot = client.ObserveRecord(new RoomRecordKey("farm.graph", "farm.crop-1.planter"));
var receipt = await api.TendFarmAsync(grant.Room.Id, grant.CharacterId, "1", "plant", requestId, stop);
var patch = await client.WaitForRecordChangeAsync(plot,
    bytes => bytes.HasValue && JsonSerializer.Deserialize<string>(bytes.Value.Span) == grant.CharacterId, stop);
```

`receipt.Revision` 是农场的持久化版本，`patch.Tick` 是 SDK 提交可见记录的房间 tick，两者使用各自的时序。超时异常包含所等条件、房间与宿主、连接状态、epoch、快照和记录 tick。调用方取消会保留原取消令牌。每个夹具同时驱动一个等待操作。退出等待后可接着复用，也可以用 `using` 关闭原生连接。HTTP 房间和席位的清理由拥有它们的测试负责。
