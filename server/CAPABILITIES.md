# 服务端功能对照与验收

实现对照本地 Colyseus `8ddb8531` 和 Nakama `e33f5e72`。Astra 复用 GameNetworkingSockets `fb56c96` 的 UDP 加密、可靠消息、拥塞控制和连接保活。表中的验收以 Astra 的 Go、MySQL、C++ 模拟和 Godot 客户端为准。

## 可扩展的实时玩法

| 功能 | Astra 基线 | 补齐后的验收 | 参考实现 |
| --- | --- | --- | --- |
| 权威房间循环、生命周期、席位重试 | 已有固定 tick、有界队列、进出通知、整队占位、严格验票和断线重连 | 现有八人 UDP、弱网、断线和重复指令测试持续通过 | Colyseus `Room`，Nakama `MatchHandler` |
| 玩法自己的可见状态 | 已实现 `World` 自定义记录、增量传输和接收者可见性 | 双席位测试覆盖基线、变化、删除、重连和私有记录，农场通过实际 UDP 接收补丁 | Colyseus `SchemaSerializer`、`StateView` |
| 玩法指令和房间外数据 | 已有带序号的玩法指令，新增已提交状态进入 tick 的入口 | 录制与重放覆盖版本化输入，晚到的旧版本不替换新版本 | Colyseus `RoomMessages`，Nakama 对局和 RPC 注册 |
| 客户端预测与命中回溯 | 通用回滚、插值时间线、快照端点回溯与离散记录历史 | 真实 UDP 验证自定义状态、视图采样、心跳静默接回及录制重演。[实时网络对照与验收](../network/QUALITY.md) | Colyseus `Predictor`、`Rewind` |
| 持久世界与离线进度 | 已实现 `Mode.Persistent` 并接入共耕农场 | 双宿主强制中止测试验证原世界、地块、成熟时间、收据和只发一次的奖励 | Nakama `StorageWrite`，Colyseus 云存档服务 |

## 大厅、匹配与社区

| 功能 | Astra 基线 | 补齐后的验收 | 参考实现 |
| --- | --- | --- | --- |
| 可筛选的房间列表 | 已支持注册标签、空位筛选、排序和分页 | 双节点验证分页和私有可见性，子地图依旧只从父地图进入 | Colyseus `RegisteredHandler`、`LobbyRoom` |
| 可配置的队列条件 | 区服、人数和等级差之外，支持玩法注册的标签条件 | 双节点验证相同标签配对，不同标签继续排队，并保存建房标签 | Nakama `LocalMatchmaker`，Colyseus `QueueRoom` |
| 实时订阅 | 已实现房间、通知、匹配和授权聊天的 SSE 变更提示，Godot 接入 | 验证跨节点变更、HTTP 恢复和聊天成员权限，退出后关闭无权限的旧订阅 | Colyseus `LobbyRoom`，Nakama `Tracker`、`StreamManager` |
| 公会 | 已有开放或邀请加入的公会、会长和干部权限、持久化公会频道 | 双节点验收创建、邀请、干部授权、频道读取、退出和解散。Godot 提供公会入口与聊天频道 | Nakama `api_group.go`、`pipeline_channel.go` |
| 赛事 | 支持配置赛程、报名、权威胜场和冠军奖励 | 临时 MySQL 验证已入队的迟到结算、报名时间、重复计分和多宿主并发发奖。Godot 提供报名和榜单，React 提供赛程配置 | Nakama `api_tournament.go`、`leaderboard_scheduler.go` |

## 数据、运营与部署

| 功能 | Astra 基线 | 补齐后的验收 | 参考实现 |
| --- | --- | --- | --- |
| 可复用的玩法存档 | 已有注册集合、私有或公开读取、服务端或本人写入和带修订的 JSON 对象 | 双节点只允许一次相同修订更新，删除重建使用新修订，分页、权限和备份覆盖 | Nakama `api_storage.go`、`storage_index.go` |
| 运营配置和观察 | React 新增配置发布记录和表单，支持按时间生效、按账号比例分发和审计 | 双节点验证版本选择、访问权限、幂等重试与审计，运行指标接入已有 Prometheus | Colyseus `GameDatabase`、`ConfigService`，Nakama 运营接口 |
| 登录平台与支付 | 可配置 Steam 验票、账号绑定、游戏会话和已成功订单的查单发货 | 模拟 Web API 验证签发身份和拒绝退款状态，MySQL 验证账号归属、金额、解绑和重复发货。真实 Steam 测试应用与凭证用于发行前联调 | Nakama `api_link.go`、`api_purchase.go`，Colyseus OAuth |
| 发布与故障恢复 | Windows x64 构建、跨节点房间、停服排空、备份恢复和多房 UDP 负载测试 | 本机同时启动多房间和真实 UDP 客户端，检查快照、输入确认和 tick 耗时。外部构建环境与公网容量各用部署记录验收 | Colyseus 服务与路由，Nakama 运行指标与排空 |

已有协议与开发数据库保持版本 v1，新能力使用新增字段和现有初始迁移。自动化验收只使用临时 MySQL 与测试账号。实时记录与持久农场的入口见 [网络协议](../network/PROTOCOL.md#自定义玩法记录) 和 [后端说明](BACKEND.md#持久玩法与共耕农场)。

Windows x64 本机回环负载记录为 8 个林地房间、64 个 UDP 客户端，持续 8 秒接收 10,304 份快照。观察到 0 次超预算 tick，房间单次 tick 耗时峰值为 0.42 毫秒。[复现命令](BACKEND.md#多房间负载检查)

## 后续能力

- 参考框架还提供脚本运行时、对象内部字段跟踪、自定义数值匹配查询、通用 JSON 字段索引、重复赛事和玩家行为分析。Astra 当前玩法由 Go 与 C++ 注册，标签采用明确条件，存档集合由业务声明。
- Steam 发行联调需要实际 App ID、发行商凭证、客户端取得的票据和成功订单。Steam 订单创建、退款追踪、移动端商店和其他身份提供方有独立的渠道集成流程。
- Windows 本机测试提供容量基准。跨机器公网延迟、长时间负载和其他系统的原生发布需要对应的部署验证。
