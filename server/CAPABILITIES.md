# 服务端功能对照与验收

实现对照本地 Colyseus `8ddb8531` 和 Nakama `e33f5e72`。Astra 复用 GameNetworkingSockets `fb56c96` 的 UDP 加密、可靠消息、拥塞控制和连接保活。表中的验收以 Astra 的 Go、MySQL、C++ 模拟和 Godot 客户端为准。

## 可扩展的实时玩法

| 功能 | Astra 基线 | 补齐后的验收 | 参考实现 |
| --- | --- | --- | --- |
| 权威房间循环、生命周期、席位重试 | 已有固定 tick、有界队列、进出通知、整队占位、严格验票和断线重连 | 现有八人 UDP、弱网、断线和重复指令测试持续通过 | Colyseus `Room`，Nakama `MatchHandler` |
| 玩法自己的可见状态 | 已实现 `World` 自定义记录、增量传输和接收者可见性 | 双席位测试覆盖基线、变化、删除、重连和私有记录，农场通过实际 UDP 接收补丁 | Colyseus `SchemaSerializer`、`StateView` |
| 玩法指令和房间外数据 | 已有带序号的玩法指令，新增已提交状态进入 tick 的入口 | 录制与重放覆盖版本化输入，晚到的旧版本不替换新版本 | Colyseus `RoomMessages`，Nakama 对局和 RPC 注册 |
| 客户端预测与命中回溯 | 本机移动重放、远端插值、林地历史命中 | 新玩法可选择待确认的本地表现。历史查询、客户端预测和权威提交分别测试 | Colyseus `Predictor`、`Rewind` |
| 持久世界与离线进度 | 已实现 `Mode.Persistent` 并接入共耕农场 | 双宿主强制中止测试验证原世界、地块、成熟时间、收据和只发一次的奖励 | Nakama `StorageWrite`，Colyseus 云存档服务 |

## 大厅、匹配与社区

| 功能 | Astra 基线 | 补齐后的验收 | 参考实现 |
| --- | --- | --- | --- |
| 可筛选的房间列表 | 已支持注册标签、空位筛选、排序和分页 | 双节点验证分页和私有可见性，子地图依旧只从父地图进入 | Colyseus `RegisteredHandler`、`LobbyRoom` |
| 可配置的队列条件 | 区服、人数和等级差之外，支持玩法注册的标签条件 | 双节点验证相同标签配对，不同标签继续排队，并保存建房标签 | Nakama `LocalMatchmaker`，Colyseus `QueueRoom` |
| 实时订阅 | 已实现房间、通知、匹配和授权聊天的 SSE 变更提示，Godot 接入 | 验证跨节点变更、HTTP 恢复和聊天成员权限，退出后关闭无权限的旧订阅 | Colyseus `LobbyRoom`，Nakama `Tracker`、`StreamManager` |
| 公会 | 已有好友、屏蔽、临时队伍和多个聊天范围 | 创建、申请或接受邀请、成员角色、持久化公会频道和退出权限均可验收 | Nakama `api_group.go`、`pipeline_channel.go` |
| 赛事 | 已有赛季榜及战斗奖励 | 可配置报名和起止时间，权威成绩入榜，结束礼包重复运行只结算一次 | Nakama `api_tournament.go`、`leaderboard_scheduler.go` |

## 数据、运营与部署

| 功能 | Astra 基线 | 补齐后的验收 | 参考实现 |
| --- | --- | --- | --- |
| 可复用的玩法存档 | 已有注册集合、私有或公开读取、服务端或本人写入和带修订的 JSON 对象 | 双节点只允许一次相同修订更新，删除重建使用新修订，分页、权限和备份覆盖 | Nakama `api_storage.go`、`storage_index.go` |
| 运营配置和观察 | 已有独立 React 运营台、审计、补发、封禁、Prometheus 和排空 | 能按权限定时发布玩法配置和查看生效版本，追踪房间及持久化异常 | Colyseus `GameDatabase`、`ConfigService`，Nakama 运营接口 |
| 登录平台与支付 | 邮箱密码、刷新、找回、游戏与运营会话分开 | 平台身份映射与验单接口可测试。真实账号绑定和支付回执需要目标平台的测试应用及凭证 | Nakama `api_link.go`、`api_purchase.go`，Colyseus OAuth |
| 发布与故障恢复 | Windows x64 构建、跨节点房间、停服排空、备份恢复已验证 | 自动化多房持续负载测试，宿主中止后检查存档、匹配和奖励。外部构建环境与公网容量各用部署记录验收 | Colyseus 服务与路由，Nakama 运行指标与排空 |

已有协议与开发数据库保持版本 v1，新能力使用新增字段和现有初始迁移。自动化验收只使用临时 MySQL 与测试账号。实时记录与持久农场的入口见 [网络协议](../network/PROTOCOL.md#自定义玩法记录) 和 [后端说明](BACKEND.md#持久玩法与共耕农场)。
