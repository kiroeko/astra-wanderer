# Colyseus 的房间扩展、检查工具与压测客户端

本页细分已有清单的 CL-C06、CL-D11、CL-D13，核对本地 Colyseus `8ddb8531` 与 Astra `0d2e30a`。下表的验收是拟执行的测试。本次核对读了注册入口、实现和相关测试源码，未运行上游 Node.js 工具。协议、房间循环和匹配核心的明细另见[主清单](COLYSEUS.md)。

## 命令与房间扩展

这个版本导出了核心 `definePlugins`、四个 `colyseus/plugins/*` 子路径，以及独立的 GeoIP 包。在工作区清单、锁文件和跟踪的源码中没有找到 `@colyseus/command` 的实现或依赖。单独的命令框架要取得其源码和版本才能比较。Astra 已有玩家动作登记与受信服务端信号，可以分别验证消息校验、串行处理、应答和重放。这两条路径也可作为项目以后实现玩法扩展的基础。[工作区登记][workspace] · [bundle 导出][exports] · [Astra 玩家动作](../../../server/platform/netcode/room_actions.go) · [Astra 服务端信号](../../../server/platform/netcode/room_signal.go)

| 编号 | 参考实现的可观察行为 | Astra 对照与验收 |
| --- | --- | --- |
| CL-X01 | 每间房有各自的插件实例。默认创建、认证、加入时插件先运行，离开与清理时房间先运行。插件可按钩子改顺序，钩子抛错会中止后续处理。[顺序与异常用例][plugin-tests] | **部分**。房间有独立 World 和初始化、提交、观察等回调。通用的插件组合及其顺序仍需实现。验收可让两种玩法复用同一扩展，在两个房间写入不同计数，记录正常加入和认证拒绝的调用顺序，并检查清理结果。[房间选项](../../../server/platform/netcode/room.go) |
| CL-X02 | 框架解析传递依赖，复用显式注册的依赖。循环依赖或自动构造失败会报错。两个插件声明同一消息键会失败，房间自己声明的处理器优先于插件。[依赖及消息归属][plugin-layout] · [冲突用例][plugin-tests] | **部分**。Astra 建房时检查动作编号重复，当前注册没有插件依赖图。若引入可组合 Go 模块，验收 A 和 B 共用同一依赖、A 与 B 成环、两个模块声明同一动作三种情况，确认错误发生在新房接受玩家前。若选择统一拒绝重复编号，将该差异写入 Go 的模块约定。 |
| CL-X03 | 空闲插件按房间时钟扫描连接。收到消息或 SDK 保活帧都算活动，可按客户端豁免，踢出前可触发回调。[IdleKick][idle] | **部分**。客户端发现房间静默后可断线重连，运营也能踢出指定成员。这两个入口与宿主主动清理静默连接的策略各有作用。若需要按玩法清理连接，分别验证仅发保活、彻底静默、豁免席位，以及离开原因与准入政策。[现有心跳规则](../../network/PROTOCOL.md) |
| CL-X04 | 用户会话插件在加入、离开、销毁时维护 Presence 反向索引，可选活房核对和清理过期记录。唯一会话插件依赖该索引，支持按条件拒新或替换旧会话。匿名连接跳过，上游也明示并发加入存在检查与写入的时间差。[会话查询][track] · [冲突处理][unique] | **规则不同**。Astra 通过 MySQL 按角色占房，重新连回原席位另有流程。若要限制同一账号下不同角色进入同种玩法，验收双节点同时申请、重连原席、旧宿主消失后再入，并明确拒新或替旧的产品规则。[角色占位](../../../server/platform/backend/room_directory.go) |
| CL-X05 | WebRTC 插件向同房玩家中继 offer、answer、ICE 并通知离开的对端。GeoIP 插件在认证时从 MMDB 查询国家。后者可使用本地库或下载源，未知地址可无结果，初次装载数据库失败可导致房间初始化失败。[信令][webrtc] · [GeoIP 数据源与初始化][geo] | **按需**。现有桌面权威战斗采用 GNS。发布语音或 P2P 功能时，再验收参与者发现、定向中继及房间隔离。若以国家信息驱动业务，应分别验证公共地址、未知地址和数据库不可用。手动选择匹配区服有独立语义。 |

## 运营台和开发调试

`@colyseus/monitor` 提供可挂载的路由和 UI。列表来自共享房间目录，单房详情经 `remoteRoomCall` 发到房间所在进程，使用者可向路由添加授权中间件。Astra 的 React 运营台使用独立的角色授权 API，适合沿用现有权限和审计约定。[Monitor 路由][monitor] · [Astra 运营接口](../../../server/platform/backend/http_admin.go) · [运营台](../../../admin/src/main.jsx)

| 编号 | 参考实现的可观察行为 | Astra 对照与验收 |
| --- | --- | --- |
| CL-X06 | 列表返回连接总数、CPU、系统内存，另返回**处理这次请求的进程**的 RSS 和进程 ID。房间列表的筛选列可包含 metadata。[列表][monitor] · [RSS 归属测试][monitor-tests] | **部分**。Astra 运行面板可选宿主，显示房间、成员、tick 与队列等，离线 profiling 可采样进程内存。拟在两台宿主启动不同负载，验证运营台刷新时每个进程的内存和节点身份对应正确，并将集群合计与单机指标分开标注。[当前负载采样](../../../server/scripts/profile_expedition.py) |
| CL-X07 | 详情默认只发房间和客户端概要、状态编码大小。显式要求状态时才返回树。长字符串以占位符和路径标记，前端按间隔刷新。[房间检查][inspect] · [默认省略与截断测试][monitor-tests] | **部分**。Astra `ManagedRoom` 已有成员和指标，玩法状态检查应有独立只读投影。验收两台节点的同名模式，分别读取指定房间和 epoch 的投影。默认请求仅返回摘要，显式展开遵循字段可见权限，过大的值给出截断路径，已关房返回明确结果。 |
| CL-X08 | 前端可对单个 session 发消息、向整房广播、断开一人、关闭房间，也能按路径设置或删除状态属性。这些操作走一条按方法名分发的远程调用。[前端操作][monitor-actions] · [房间扩展实现][inspect] | **已有及替代**。Astra 已有按角色踢人和关房。受信业务信号通过注册名在权威 tick 执行。针对业务状态的运营调整可走列名登记、载荷校验、角色授权及审计。直接写任意状态树与可重放模拟、MySQL 资产归属不符。若需要运营通知，验收指定席位与广播的接收者集合，以及失效房号的错误。 |
| CL-X09 | Playground 可在调试连接加入时发送已注册的消息类型与验证器生成的 JSON Schema。它还提供单进程 CPU profile 的开始、停止、状态和下载，新请求可以辨别已有采样。[消息发现][playground-messages] · [CPU 采样][profiler] | **部分**。Astra 的 Welcome 可校验**状态字段**契约，玩法动作的 Go 验证函数没有自动导出载荷描述。若增加调试工具，分别验收状态与动作列表、合规及错误载荷。线上按宿主开启 CPU 采样属于独立运维能力，可验收权限、并行启动冲突、取消与报告归属。[Astra 字段契约](../../network/STATE_SCHEMA.md) |

## 压测与测试工具

`@colyseus/loadtest` 的实际执行入口是场景程序调用导出的 `cli(main)`。旧的 npm bin 只显示调用方式后退出。负载发生在客户端进程。库包装 SDK 的建房与入房方法，观察底层 `ws` 消息，终端 UI 使用 `blessed`。[场景入口][load] · [旧 bin][load-bin] · [依赖清单][load-package]

| 编号 | 参考实现的可观察行为 | Astra 对照与验收 |
| --- | --- | --- |
| CL-X10 | 场景收到 endpoint、房间名或 ID、clientId 等参数。工具逐一等待 `main` 返回，再等待配置的 delay 后启动下一个连接。这是串行发起节奏，实际到达间隔还包含场景耗时。[启动循环][arrival] | **部分**。`profile_expedition.py` 支持房间数、时长及 CPU 亲和性，固定启动 `expedition-profile` 场景。保留同一套宿主和数据库监测，只替换客户端场景为探索或农场。验收目标席位、实际入房时间分布、成功失败数，确认发生器等待慢客户端时报告的是实测到达率。[现有发生器](../../../server/scripts/profile_expedition.py) |
| CL-X11 | 批量重建会关闭已记录的连接，清空列表并重跑场景回调。恢复原席位取决于场景逻辑。`retryFailed` 有参数解析。在该版本中，失败处理只记录错误和次数，工具自身没有按该参数重新连接的执行分支。[失败处理与批量重建][arrival] | **部分**。Astra 已有 SDK 断线恢复和真实 UDP 专项验收。通用压测入口应分开模拟原席恢复、首次发票重新加入和入房失败重试，校对 epoch、角色、消费序号，以及新建与找回席位各自的计数。[当前弱网验收](../../network/QUALITY.md) |
| CL-X12 | 工具累计发送与接收的 WebSocket 消息字节，记录连上、离开、失败次数。按需把运行日志写入文件。这些字节计数反映客户端消息层。[消息计量][load-bytes] | **部分**。Astra 可以导出真实 SDK 快照率、RTT、宿主 tick 直方图、MySQL I/O 和进程占用。已有原生负载用例还统计快照载荷字节。拟在多场景报告中说明每项指标的观测层，按连接阶段归类错误，并分别给出双向应用载荷。GNS 协议开销若单独提供，应注明计数来源。[硬件实测](../LOAD_PROFILE.md) · [快照载荷计数](../../../server/game/native/load_windows_test.go) |
| CL-X13 | `@colyseus/testing` 可启动测试宿主、建立 SDK 连接，并分别等下一条指定消息、模拟步或状态补丁。可以写出按事件条件推进的玩法测试。[测试宿主][testing] · [事件等待][testing-wait] | **部分**。Astra 有 Go 房间测例、真实 SDK 及 MySQL 测试入口。若要提供玩法作者可复用的测试夹具，验收用同一入口运行两个模式，区分“动作已消费”“下一 tick”“字段变更已到客户端”，并在失约时返回超时诊断。[测试入口](../../../server/scripts/test-network.ps1) |

上述工具中，最先能检验本项目规模假设的是 **CL-X10、CL-X11**。同一批客户端分别执行正常入房、批量断线和恢复，可以在同一份报告里关联登录/发票、席位恢复与 tick 延迟。其次是 **CL-X07**：定位某个繁忙房间时，运营者需要知道自己读取的是哪个权威 tick、哪些字段，以及哪台宿主。Cocos Creator 的只读 SDK 资源挂载服务于其他编辑器生态，当前 Godot 客户端使用 C# SDK，故在客户端发行候选中单列。[Cocos 扩展声明][cocos]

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
