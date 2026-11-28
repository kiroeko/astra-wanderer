# 房间生命周期插件

在 Go 的 `RoomOptions.Plugins` 注册插件。同一份定义可供多个玩法使用，平台为每个房间和 epoch 调用一次 `New`。构造函数取得房间名、epoch 及直接依赖在当前房间发布的 `Value`。房间里的可变数据应在 `New` 内创建。插件定义、默认参数和依赖列表在注册后保持只读。[Go API](../../server/platform/core/netcode/room_plugins.go)

```go
memberCount := &netcode.RoomPlugin{
    Name: "member-count",
    New: func(_ netcode.RoomPluginContext) (netcode.RoomPluginHooks, error) {
        active := make(map[netcode.ActorID]struct{})
        return netcode.RoomPluginHooks{
            Join: netcode.RoomPluginHook[netcode.RoomPluginPeer]{
                Run: func(peer netcode.RoomPluginPeer) error {
                    active[peer.Actor] = struct{}{}
                    return nil
                },
            },
            Leave: netcode.RoomPluginHook[netcode.RoomPluginPeer]{
                Run: func(peer netcode.RoomPluginPeer) error {
                    delete(active, peer.Actor)
                    return nil
                },
            },
            Value: func() int { return len(active) },
        }, nil
    },
}
options.Plugins = []*netcode.RoomPlugin{memberCount}
```

依赖通过 `Dependencies` 声明，可传递引用。依赖先构造，同一名称在一个房间内只构造一次。模式可显式注册同名定义，为默认依赖补充配置。没有显式覆盖时，两个不同定义不能占用同一个依赖名。重复注册、无效依赖和循环会在启动世界前报错。依赖提供的服务仍由该房间的所有者调用，服务可用 Go 接口声明其方法。

## 生命周期与顺序

| 钩子 | 默认时机 |
| --- | --- |
| `Create` | 创建并验证初始 `World` 前。选 `RoomPluginAfter` 可在其后执行。 |
| `Authorize` | 票据或重连凭据通过基本校验之后，申请连接改变席位之前。输入 `RoomJoinAttempt` 包含已认证席位和最近提交的只读状态查询。回调返回 `RoomJoinDecision`。拒绝新入房仍消费一次性票；拒绝接管则保留旧连接和凭据。C# 可读取通过 `JoinDenialReasons` 预先登记的安全拒绝原因。 |
| `Join` | 初次加入，在登记新席位并提交本 tick 的进房输入前。 |
| `Disconnect` | 已有重连凭据的席位留在房间时，在旧链接移除后执行。`Departure` 区分掉线和新链接替换旧链接。 |
| `Reconnect` | 重连认证通过且旧链接卸下后，在接入新链接前执行。同一席位保留原 Actor ID。 |
| `Leave` | 在主动释放、权威 World 踢出、断线后没有续接凭据或保留期结束移除席位后执行。`Departure` 记录不同终止原因。关房按 Actor ID 顺序通知尚存席位。 |
| `Close` | 世界关闭后释放插件资源。房间初始化中途失败时，也尝试清理所有已返回的插件实例。 |

除 `Authorize` 外，钩子可按对应操作指定 `RoomPluginBefore` 或 `RoomPluginAfter`。同一阶段内，创建、认证、加入、掉线和重连按依赖优先顺序执行，没有依赖约束时沿用注册顺序。终止席位与关房在各自阶段内按逆序释放，互相依赖的清理钩子应放在同一阶段。席位钩子在房间循环串行执行，常规输入包含身份、Actor ID、阶段和 tick。准入专用投影仅允许按 Actor ID 或房间全局记录键读取最近提交帧的副本。[准入与离席协议](../network/PROTOCOL.md#房间准入与权威离席)钩子应尽快完成，避免同步等待同一房间的控制调用或执行阻塞 I/O。

正常阶段的错误或 panic 会中止当前处理并关闭该房，其他房间继续推进。准入拒绝不走故障清理。`Leave` 和 `Close` 会继续执行全部清理回调，`Room.Err()` 保留原始原因及清理错误。未登记的拒绝原因不会发送给客户端，故障路径沿用通用失败码。构造函数准备到一半出错时，可一并返回含 `Close` 的实例，平台会调用它。构造函数内部抛出 panic 前尚未返回的资源由构造函数释放。

## 玩家动作与重放

插件可通过 `Actions` 登记动作编号和校验函数。编号与玩法自身的 `Actions` 使用同一个注册表，任何重复编号都会使建房失败。配置了任一动作列表后，未登记的编号会被拒绝。通过校验的载荷进入既有 `TickInput.Commands`，由 `World.Step` 决定结果和响应。插件钩子收不到可写的房间状态或 `World`，也不会进入离线重放。重放使用已经通过准入的席位输入和动作，继续由同一套模拟规则计算。

参考实现为 Colyseus `8ddb8531` 的生命周期组合与依赖装载。Astra 使用 Go 工厂和有界的回调输入，动作编号只允许一个所有者，认证与清理遵循上面的席位规则。[上游插件实现](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/RoomPlugin.ts)

从仓库根目录运行 `go -C server/platform test ./core/netcode -run TestRoomPlugin -count=1`。验收通过真实房间与服务器循环发送 v1 入房、重连和动作消息，覆盖跨房间状态隔离、共享依赖、重复登记、失效票据、拒绝重连、到期清理、故障隔离和动作重放。
