# Colyseus 的房间扩展、检查工具与压测客户端

本页细分已有清单的 CL-C06、CL-D11、CL-D13，核对本地 Colyseus `8ddb8531` 与 Astra `0d2e30a`。下表的验收是拟执行的测试。本次核对读了注册入口、实现和相关测试源码，未运行上游 Node.js 工具。协议、房间循环和匹配核心的明细另见[主清单](COLYSEUS.md)。

## 命令与房间扩展

这个版本导出了核心 `definePlugins`、四个 `colyseus/plugins/*` 子路径，以及独立的 GeoIP 包。在工作区清单、锁文件和跟踪的源码中没有找到 `@colyseus/command` 的实现或依赖。单独的命令框架要取得其源码和版本才能比较。Astra 已有玩家动作登记与受信服务端信号，可以分别验证消息校验、串行处理、应答和重放。这两条路径也可作为项目以后实现玩法扩展的基础。[工作区登记][workspace] · [bundle 导出][exports] · [Astra 玩家动作](../../../server/platform/core/netcode/room_actions.go) · [Astra 服务端信号](../../../server/platform/core/netcode/room_signal.go)

| 编号 | 参考实现的可观察行为 | Astra 对照与验收 |
| --- | --- | --- |
| CL-X01 | 每间房有各自的插件实例。默认创建、认证、加入时插件先运行，离开与清理时房间先运行。插件可按钩子改顺序，钩子抛错会中止后续处理。[顺序与异常用例][plugin-tests] | **已有**。每房每代次构造独立插件实例。创建、认证、加入和重连按依赖顺序执行，离席和关闭逆序释放，可声明前后阶段。准入拒绝只影响申请链接，其他生命周期故障停止该房并尝试所有清理。回归覆盖两个房间、正常加入、认证拒绝及构造故障。[Astra 插件](../ROOM_PLUGINS.md) · [回归](../../../server/platform/core/netcode/room_plugins_test.go) |
| CL-X02 | 框架解析传递依赖，复用显式注册的依赖。循环依赖或自动构造失败会报错。两个插件声明同一消息键会失败，房间自己声明的处理器优先于插件。[依赖及消息归属][plugin-layout] · [冲突用例][plugin-tests] | **已有**。依赖传递解析，同一实例复用，循环或构造失败时拒绝建房。玩法和插件声明同一动作编号会失败，上游由房间自身处理器覆盖同名插件。回归核对共用依赖、循环和重复动作。[依赖与动作](../ROOM_PLUGINS.md) · [回归](../../../server/platform/core/netcode/room_plugins_test.go) |
| CL-X03 | 空闲插件按房间时钟扫描连接。收到消息或 SDK 保活帧都算活动，可按客户端豁免，踢出前可触发回调。[IdleKick][idle] | **按需**。GNS 链路保活、续接窗口、运营踢人和权威 World 终止席位已验收。Astra 未注册上游那种可豁免的逐房空闲扫描器。若采用该规则，分别验只有保活、完全静默、豁免席位和终止原因。[准入与离席](../../network/PROTOCOL.md#房间准入与权威离席) |
| CL-X04 | 用户会话插件在加入、离开、销毁时维护 Presence 反向索引，可选活房核对和清理过期记录。唯一会话插件依赖该索引，支持按条件拒新或替换旧会话。匿名连接跳过，上游也明示并发加入存在检查与写入的时间差。[会话查询][track] · [冲突处理][unique] | **规则不同**。Astra 通过 PostgreSQL 按角色占房，重新连回原席位另有流程。若要限制同一账号下不同角色进入同种玩法，验收双节点同时申请、重连原席、旧宿主消失后再入，并明确拒新或替旧的产品规则。[角色占位](../../../server/platform/backend/room_directory.go) |
| CL-X05 | WebRTC 插件向同房玩家中继 offer、answer、ICE 并通知离开的对端。GeoIP 插件在认证时从 MMDB 查询国家。后者可使用本地库或下载源，未知地址可无结果，初次装载数据库失败可导致房间初始化失败。[信令][webrtc] · [GeoIP 数据源与初始化][geo] | P2P 游戏联机属于范围外项目，桌面客户端通过 GNS 连接权威宿主。GeoIP 按发布需求考虑，以国家信息驱动业务时需验证公共地址、未知地址和数据库不可用。手动选择匹配区服有独立语义。[联机模拟实现范围](../ARCHITECTURE.md#联机模拟实现范围) |

## 运营台和开发调试

`@colyseus/monitor` 提供可挂载的路由和 UI。列表来自共享房间目录，单房详情经 `remoteRoomCall` 发到房间所在进程，使用者可向路由添加授权中间件。Astra 的 React 运营台使用独立的角色授权 API，适合沿用现有权限和审计约定。[Monitor 路由][monitor] · [Astra 运营接口](../../../server/platform/backend/http_admin.go) · [运营台](../../../admin/src/main.jsx)

| 编号 | 参考实现的可观察行为 | Astra 对照与验收 |
| --- | --- | --- |
| CL-X06 | 列表返回连接总数、CPU、系统内存，另返回**处理这次请求的进程**的 RSS 和进程 ID。房间列表的筛选列可包含 metadata。[列表][monitor] · [RSS 归属测试][monitor-tests] | **已验证资源读数**。Astra 按所选节点返回进程与操作系统的资源。真实双进程核验了 PID、驻留内存、CPU 采样及远端 Prometheus 指标。目录元数据显示由房间管理入口跟踪。[宿主资源](../HOST_RESOURCES.md) |
| CL-X07 | 详情默认只发房间和客户端概要、状态编码大小。显式要求状态时才返回树。长字符串以占位符和路径标记，前端按间隔刷新。[房间检查][inspect] · [默认省略与截断测试][monitor-tests] | **已有**。运营页按权限读取固定房间与 epoch，默认显示摘要，按需展开模式提供的状态树。投影有大小和期限限制。Astra 对超限给出明确错误，上游可逐个截断长值并标出路径。双宿主回归覆盖权限、现役状态、大小上限和销房。[房间检查](../ROOM_INSPECTION.md) · [回归](../../../server/platform/backend/room_inspection_postgres_test.go) |
| CL-X08 | 前端可对单个 session 发消息、向整房广播、断开一人、关闭房间，也能按路径设置或删除状态属性。这些操作走一条按方法名分发的远程调用。[前端操作][monitor-actions] · [房间扩展实现][inspect] | **已有及替代**。Astra 已有按角色踢人和关房。受信业务信号通过注册名在权威 tick 执行。针对业务状态的运营调整可走列名登记、载荷校验、角色授权及审计。直接写任意状态树与可重放模拟、PostgreSQL 资产归属不符。若需要运营通知，验收指定席位与广播的接收者集合，以及失效房号的错误。 |
| CL-X09 | Playground 可在调试连接加入时发送已注册的消息类型与验证器生成的 JSON Schema。它还提供单进程 CPU profile 的开始、停止、状态和下载，新请求可以辨别已有采样。[消息发现][playground-messages] · [CPU 采样][profiler] | **已交付**。运营可按房间 epoch 读取实际二进制动作目录及声明的载荷长度，额外的 Go 校验仍在原准入和模拟路径执行。按节点启动、停止和下载 Go pprof，验证独立权限、单进程并发排斥、审计失败和结果归属。[动作目录](../ROOM_INSPECTION.md#查看动作目录) · [CPU 采样](../HOST_RESOURCES.md#go-cpu-采样) |

## 压测与测试工具

`@colyseus/loadtest` 的实际执行入口是场景程序调用导出的 `cli(main)`。旧的 npm bin 只显示调用方式后退出。负载发生在客户端进程。库包装 SDK 的建房与入房方法，观察底层 `ws` 消息，终端 UI 使用 `blessed`。[场景入口][load] · [旧 bin][load-bin] · [依赖清单][load-package]

| 编号 | 参考实现的可观察行为 | Astra 对照与验收 |
| --- | --- | --- |
| CL-X10 | 场景收到 endpoint、房间名或 ID、clientId 等参数。工具逐一等待 `main` 返回，再等待配置的 delay 后启动下一个连接。这是串行发起节奏，实际到达间隔还包含场景耗时。[启动循环][arrival] | **等价**。同一脚本驱动真实 GNS 探索和农场。支持房间数、席位数、入房间隔和测量时长。记录实际发起入房的间隔、成功入房间隔及等待基线时长。多房同时运行，全部就绪后才进入测量。[通用负载报告](../LOAD_PROFILE.md#通用房间负载报告) |
| CL-X11 | 批量重建会关闭已记录的连接，清空列表并重跑场景回调。恢复原席位取决于场景逻辑。`retryFailed` 有参数解析。在该版本中，失败处理只记录错误和次数，工具自身没有按该参数重新连接的执行分支。[失败处理与批量重建][arrival] | **等价**。SDK 分开验证真实无效票后重试、批量恢复原席、全部离房后重新领票。原席保留房间代次、Actor、令牌和输入进度。重新入房获得新 Actor 和令牌，核对完整基线与后续输入确认。[批次流程](../../../client/network/Astra.Network.Tests/RoomLoad.cs) |
| CL-X12 | 工具累计发送与接收的 WebSocket 消息字节，记录连上、离开、失败次数。按需把运行日志写入文件。这些字节计数反映客户端消息层。[消息计量][load-bytes] | **等价**。SDK 分可靠和不可靠通道记录收发的应用消息及字节数。v1 JSON 同时报告各阶段、工作负载、宿主和 PostgreSQL 的实测量。入房失败时保留已取得的记录，并以退出码标明未完成。[脚本](../../../server/scripts/profile_rooms.py) · [SDK 计量口径](../../network/QUALITY.md#sdk-应用消息流量) |
| CL-X13 | `@colyseus/testing` 可启动测试宿主、建立 SDK 连接，并分别等下一条指定消息、模拟步或状态补丁。可以写出按事件条件推进的玩法测试。[测试宿主][testing] · [事件等待][testing-wait] | **等价**。双宿主运行入口接入可复用 C# 房间夹具，在演练和农场分别验证权威快照、指定序号回执与实际记录变更。测试同时覆盖序号关联、不同记录、超时诊断和取消。[SDK 房间测试](../ROOM_TESTING.md) |

定位压测中的繁忙房间时，可从报告中的房间 ID 进入 CL-X07 的运营快照与记录检查。Cocos Creator 的只读 SDK 资源挂载服务于其他编辑器生态，当前 Godot 客户端使用 C# SDK，故在客户端发行候选中单列。[房间检查](../ROOM_INSPECTION.md) · [Cocos 扩展声明][cocos]

[workspace]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/pnpm-workspace.yaml
[exports]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/bundles/colyseus/package.json#L25
[plugin-tests]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/bundles/colyseus/test/RoomPlugin.test.ts#L64
[plugin-layout]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/RoomPlugin.ts#L328
[idle]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/bundles/colyseus/src/plugins/idle-kick.ts#L80
[track]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/bundles/colyseus/src/plugins/track-user-sessions.ts#L43
[unique]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/bundles/colyseus/src/plugins/unique-session.ts#L24
[webrtc]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/bundles/colyseus/src/plugins/webrtc.ts#L48
[geo]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/room-plugins/geoip/src/GeoIPPlugin.ts#L65
[monitor]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/monitor/src-backend/index.ts#L32
[inspect]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/monitor/src-backend/ext/Room.ts#L63
[monitor-tests]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/bundles/colyseus/test/Monitor.test.ts#L29
[monitor-actions]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/monitor/src/components/RoomInspect.tsx#L150
[playground-messages]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/playground/src-backend/colyseus.ext.ts#L13
[profiler]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/playground/src-backend/index.ts#L149
[load]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/loadtest/src/index.ts#L31
[load-bin]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/loadtest/bin.cjs
[load-package]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/loadtest/package.json
[arrival]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/loadtest/src/index.ts#L387
[load-bytes]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/loadtest/src/index.ts#L430
[testing]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/testing/src/TestServer.ts#L7
[testing-wait]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/testing/src/Room.ext.ts#L39
[cocos]: https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/sdk/cocos-creator-3-extension/colyseus-sdk/package.json
