# 类型化房间状态 v1

同一份 JSON 文件声明一类对象的记录集合和字段。Go 的 `ParseStateSchema` 和 C# 的 `StateSchema.Parse` 在载入时校验版本、字段类型和重名。玩法负责分发该文件，并在两端绑定对象。例如北门可声明开合角度、已使用次数及提示文字。[完整示例](../../network/examples/switch.schema.json)

创建房间时将声明加入 `RoomOptions.StateSchemas`。使用托管玩法时，入口在 `backend.Mode.Options.StateSchemas`。首次加入和重连均通过 `Welcome.state_contracts` 发布集合、字段类型和可丢弃字段，目录上限 8 KiB。SDK 在激活房间前检查已绑定的声明，运行中新增绑定时也检查当前目录。服务端可以增加字段。客户端要求的集合或字段缺失、字段类型或交付方式改变时，错误包含具体名称，类型不同时还会报告双方类型。单个对象的可选字段仍可在运行中出现和移除。房间没有声明集合时发送空目录。握手缺少目录时，SDK 会拒绝进入房间。

| Schema 类型 | Go | C# | 渲染 |
| --- | --- | --- | --- |
| `bool` | `bool` | `bool` | 保持下界值 |
| `int64` | `int64` | `long` | 保持下界值 |
| `float64` | 有限 `float64` | 有限 `double` | `interpolate: true` 开启线性插值 |
| `string` | UTF-8 `string` | `string` | 保持下界值 |

一个字段占一条 `RoomRecord`。集合名来自 `collection`，记录 ID 为 `对象ID.字段名`，值为 UTF-8 JSON 标量。字段名最多 32 个字符，可用小写 ASCII 字母、数字、下划线和连字符。合成 ID 最多 48 个字符。单字段编码后最多 1,024 字节。超过单包预算的视图分批发送。[区域筛选与发送预算](PROTOCOL.md#开放世界的区域订阅)

## Go 发布

```go
type Gate struct {
    Open  bool
    Angle float64
    Uses  int64
    Label string
    Hint  *string
}

schema, err := netcode.ParseStateSchema(definition)
if err != nil { return err }
binding, err := schema.Bind("north", 0, &world.gate)
if err != nil { return err }
// Keep the binding in the World, then publish the current values in each Frame.
frame.Records, err = binding.AppendRecords(frame.Records)
```

默认按导出成员名的小写形式绑定，也可用 Go 的 `json` 标签指定名字。每个字段有独立的值，普通字段在值变化时发可靠补丁。Go 指针为 nil 时省略字段，接收者会收到移除。整个对象停止发布时，其所有字段退出视野。`Bind` 的第二个参数指定字段所有者，0 表示公开，房间仍可用 `VisibleRecord` 收窄可见范围。

### 发布区域机关

放在地图上的对象可以复用同一个字段声明和绑定。世界通过 `RecordGrid()` 返回格子边长及订阅半径，房间根据玩家权威坐标维护订阅。初始化时发布每个对象一次。后续每个 tick 只访问玩法本次改动或移动过的绑定。

```go
// InitialFrame publishes every gate. In Step, visit only dirty gates.
frame.RegionChanges, err = binding.AppendRegionChanges(frame.RegionChanges, space, x, z)
if err != nil { return netcode.Frame{}, err }
```

相同位置及值不会产生变更。对象搬家会重定位各字段，可选字段变回 nil 时自动删除对应键。玩法销毁对象时调用 `frame.RegionChanges = binding.RemoveRegionRecords(frame.RegionChanges)`。一个 tick 内先完成同一对象的全部玩法修改，再发布一次。客户端走远只改变该席位的订阅，服务端继续保留对象。[完整网络协议](PROTOCOL.md#开放世界的区域订阅)

如果声音、动画或其他效果要等同一步的字段更新，在 `Frame.Events` 中添加带 `AfterRecords: true` 的 `WorldEvent`。用 `Area` 指定区域或用来源、目标 Actor 表达该效果的可见范围。C# 的记录绑定先完成更新，随后可从 `GameClient.Events` 读取效果。[状态和效果的顺序](PROTOCOL.md#状态和效果的顺序)

## C# 消费

```csharp
using var binding = StateSchema.Parse(File.ReadAllText(path)).Bind<Gate>(client, "north");
var rendered = new Gate();
binding.Updated += update =>
{
    if (binding.Latest is { } state)
        ApplyAuthoritativeState(state, update.Tick, update.ConsumedInputSequence);
};
// After each GameClient.Update, render into the same object.
if (binding.RenderInto(client.RemoteRenderTick, rendered))
    Draw(rendered);
```

`Gate` 是具备无参构造函数的普通类。SDK 按公开可写属性或字段名的小写形式绑定，也可用 `JsonPropertyName` 指定名字。可选标量用 nullable 类型表达。缺失字段恢复为成员类型的默认值。全部字段缺失时，`Latest` 为 null。业务把 `Latest` 作为只读权威值，`RenderInto` 使用调用方提供的展示对象。

`Updated` 携带这次记录状态的权威 tick 与已消费输入序号。按世界 tick 预测的模型把 tick 交给 `RollbackBuffer.Reconcile`。只随输入步进的模型可以用消费序号作为重演索引。加入和重连时用基线重设缓冲，并依次补回待确认的本地样本。门的测试覆盖输入先行预测、权威纠偏、角度插值、可选字段移除和同一席位恢复。

## 可丢弃字段

可以在同一对象里可靠地同步机关开关，并用可丢弃更新同步展示用的角度。两端从同一份 Schema 读取 `unreliable` 属性。

```json
{"name":"angle","type":"float64","interpolate":true,"unreliable":true}
```

房间通过可靠基线或补丁发送字段的初值和移除。之后按发布节奏发送当前绝对值，重复发送稳定值可弥补最后一次变化恰好丢包。服务器只向当前有权限且已建立可靠字段的席位投影。重建字段、重新入区或重连时，客户端使用新建立的值，旧订阅的包会被丢弃。玩法在同一 tick 复用仍在输出中的对象键时，可调用 `BoundState.SetIncarnation` 设置新的确定性实例标识，直接构造记录的玩法使用 `RoomRecord.Incarnation`。每次同键重建应给出不同的标识。[发布配置](../server/CONFIGURATION.md#房间频率和容量) · [网络协议](PROTOCOL.md#可丢弃的字段更新)

`StateBinding.RenderInto` 按更新的来源 tick 单独采样可丢弃字段，并对声明了 `interpolate: true` 的字段插值。`GameClient.TryGetProjectedRecord` 可直接读取某字段当前的值和来源 tick，初值来自可靠记录。`RecordProjectionUpdated` 在接受一批更新后报告该批的来源 tick。`StateBinding.Latest`、`Updated` 和回滚输入水位仍按可靠记录推进。依赖 `AfterRecords` 的玩法状态应以可靠字段表达。

### 逐席投影优先级

玩法可以在 `RoomOptions.ProjectionPriority` 配置逐席优先级。回调收到观察者的权威状态，以及已通过当前可见性和可靠版本检查的候选字段。可以参考观察者与对象的距离、字段归属和展示用途。回调运行在房间步进中，输入为只读，适合执行内存查询及简单比较。省略回调时沿用普通轮转。

```go
options.ProjectionPriority = func(observer netcode.ActorState, field netcode.RoomRecord) netcode.RecordProjectionPriority {
    if field.Owner == observer.ID {
        return netcode.RecordProjectionHigh
    }
    return netcode.RecordProjectionNormal
}
```

启用后，每包先给所有字段的公平轮转预留四分之一的字节和条目配额，再按 `High`、`Normal`、`Low` 选择剩余候选。每席每次最多检查 256 个锚点，两个游标随发布推进。发送槽等待网络循环时，房间继续用当前绝对值刷新同一轮转区间。启用优先级也遵守每包 16 KiB、128 条的协议限制。优先级只影响可丢弃值的选取。字段建立、移除、可靠提交、AOI 及个人归属仍由原有规则决定。 [优先级与慢席轮转回归](../../server/platform/core/netcode/record_projection_priority_test.go)
