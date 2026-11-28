# 匹配玩法扩展

服务端玩法可以通过 Go 的 `backend.Mode.Matchmaking` 注册 `backend.MatchPolicy`。客户端继续使用同一套匹配、取消和席位接口。数值、字符串、标签、地区和等级条件仍按[匹配协议](BACKEND.md#大厅筛选与实时更新)执行。

## 比较候选票据

`Compare(ctx, candidate, group)` 可以在默认条件通过后添加玩法限制。平台按候选顺序尝试将整张票据加入当前组，只有返回 `true` 才继续尝试。回调可读取票据的玩家数量、等级范围、地区、标签、属性以及成员的账号和角色 ID。组队票据保留整体入场。

例如，声明 `Mode.StringProperties` 中的 `build` 后，可让同一局只接纳使用同一构筑的票据。

```go
mode.Matchmaking.Compare = func(ctx context.Context, candidate backend.MatchTicketView, group backend.MatchGroupView) bool {
    build, hasBuild := candidate.StringProperty("build")
    firstBuild, firstHasBuild := group.Ticket(0).StringProperty("build")
    return hasBuild && firstHasBuild && build == firstBuild
}
```

比较在逐张扩展候选组时调用。回调应以当前组为输入，能够处理任意可行的前缀。应在回调返回前完成对组视图的读取。平台保持原有的候选窗口、有限回溯和等待后的重试顺序。

## 选好队伍后的房间计划

`OnGroupReady(ctx, batch)` 在平台把选中的票据保存在同一个批次后运行。批次给出模式、稳定批次 ID，以及按入队时间和票据 ID 排序的票据。它可返回以下计划之一。

| 返回值 | 平台动作 |
| --- | --- |
| `MatchRoomPlan{}` | 创建默认的隐藏匹配房间。 |
| `MatchRoomPlan{RoomName: "训练营"}` | 按给定名称创建同模式的隐藏房间，使用已匹配的房间标签。 |
| `MatchRoomPlan{RoomID: id}` | 使用同模式、标签符合要求且可预留席位的已有房间。 |

平台先把计划写入 MySQL，再执行建房、预留并签发票据。一个节点中断后，其他节点使用同一计划继续分配。选房和预留沿用房间权限、容量和宿主租约检查。显式提交 `room_id` 的玩家走指定房间流程。没有注册策略的玩法继续使用默认匹配流程。

## 执行和重试约定

同一玩法的宿主应部署相同策略。回调只读取给定数据并计算结果，外部写入和房间分配由平台负责。已提交计划前，故障恢复可能在另一节点重复调用同一个批次，应为相同输入产生相同结果。

比较和房间计划每次分别有 50 和 100 毫秒预算，每个宿主同一玩法同时运行一个策略调用。应用代码应响应上下文取消。超过预算的调用结果失效，卡住的调用占用其玩法的执行槽，其他玩法可以继续处理。回调在服务端匹配控制流程执行。

比较失败时，票据保持排队。房间计划返回普通错误或超时后，平台延迟两秒尝试同一个批次。返回 `backend.ErrMatchGroupRejected`、返回无效计划或发生 panic 时，该批次变为 `failed`，客户端可取消后重新排队。

在计划落库前，客户端可以取消自己的票据，批次中的其他票据回到原队列并保留原入队时间。新选中的组使用新的批次 ID。计划开始分配席位后，取消服从原有的席位分配规则。
