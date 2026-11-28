# Astra 游戏服务端

Go 的房间库位于 `server/netcode/`，导入路径为 `github.com/kiroeko/astra-wanderer/server/netcode`。它维护房间的权威状态、输入队列、同步与回放。Windows C 接口把 GameNetworkingSockets 的 UDP 传输和现有 C++20 simulation 接到 Go 服务端与 Godot C# 客户端。两端共用同一份 [Protobuf v1 定义](../../network/astra/v1/network.proto)。

```mermaid
flowchart LR
    Godot[Godot 输入与渲染] --> CSharp[Astra.Network 本地预测与插值]
    CSharp --> |UDP| Go[Astra Go 服务端]
    Go --> RoomA[房间 A 固定 tick]
    Go --> RoomB[房间 B 固定 tick]
    RoomA --> WorldA[独立模拟实例]
    RoomB --> WorldB[独立模拟实例]
    CSharp --> Move[共享 C++ 位移函数]
    WorldA --> Move
    WorldB --> Move
```

房间与独立的快照频率参考 Colyseus。每房间串行 tick、有界输入队列和网络循环的分工参考 Nakama。GameNetworkingSockets 是实际传输依赖，提供 UDP 的拥塞控制和可靠消息交付。[Colyseus Room](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/core/src/Room.ts) · [Nakama MatchHandler](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/match_handler.go) · [GameNetworkingSockets](https://github.com/ValveSoftware/GameNetworkingSockets/tree/fb56c96a24aaf389cd712fbdcae6a3b7e5279987)

## 项目目录

| 目录 | 内容 |
| --- | --- |
| [cmd/](../../server/cmd/) | `astra` 启动正式账号和游戏宿主，执行配置检查、数据库迁移和回放。`arena` 与 `playtest` 提供本地演练入口。 |
| [netcode/](../../server/netcode/) | Go 房间循环、连接和席位、输入与快照、历史回溯、状态契约、录制和回放。 |
| [internal/outbox/](../../server/internal/outbox/) | 按消息类型接收、持久保存和重试投递，处理器由启动入口注册。[框架与玩法分层、同步调度](SCHEDULING.md) |
| [gameplay/farm/](../../server/gameplay/farm/) · [gameplay/exploration/](../../server/gameplay/exploration/) | 持久农场的权威世界，以及探索地图、守卫与掉落的配置和规则。 |
| [backend/](../../server/backend/) | HTTP 账号与角色、入房和匹配、MySQL 存档与迁移、节点目录和运营接口。 |
| [native/](../../server/native/) · [bridge/](../../server/bridge/) | Go 对原生 DLL 的调用和真实 UDP 集成测试，以及连接 GameNetworkingSockets、C++ simulation 的 C 接口实现。 |
| [wire/](../../server/wire/) | 从共享网络协议生成的 Go 消息。 |
| [configs/](../../server/configs/) | 正式宿主的启动配置示例与本机私有文件。 |
| [scripts/](../../server/scripts/) | 依赖安装、原生构建、联网测试、临时 MySQL 验收与备份脚本。 |
| [docs/server/](./) | [启动和运行配置](CONFIGURATION.md)、[后端部署与运营](BACKEND.md)、[持久数据格式](DATA.md)、[回放工具](REPLAY.md)、[能力对照与验收](CAPABILITIES.md)。 |
| `deps/` · `out/` | 本机初始化下载的第三方依赖，以及构建、测试、打包产生的文件。 |

## 服务端和登录接口

调用方通过 `NewServer` 设置验票回调。应用服务可在运行时调用 `AddRoom` 和 `RemoveRoom` 开关房间，并决定谁有权执行这些操作。每个房间取得自己的 `World`、初始数据、tick 和 epoch。验票回调返回 `Admission`，含稳定的玩家身份和可选的角色初始数据。验票使用内存数据或本地校验签名，避免阻塞处理其他连接的网络循环。

账号、房间成员关系和角色存档可由登录与角色服务持久化到 MySQL。应用层提前读取存档，经由验票回调将角色数据交给房间。新席位的 `SeatChange.Initial` 携带这份数据，录制也包含它。房间级初始数据交给世界工厂。当前房间与重连席位保存在进程内，整局重放可写文件。

`World.Step` 接收这一 tick 的玩家进出、每个角色的持续移动方向、一次性指令及只读历史接口。房间框架默认支持八个席位。C++ `Arena` 适配器支持两个玩家席位与一个共享 NPC。当所有席位都失效后，下一位玩家加入时从一场新的对打开始。每房间使用独立的世界工厂结果。具体类型、状态和事件见 [网络协议与时序](../network/PROTOCOL.md)。

## Windows x64 构建

准备 Python 3.10 及以上、Git、Go、VS 2026 C++ 工具链和支持 `Visual Studio 18 2026` 生成器的 CMake。在仓库根目录运行一次初始化脚本。

```powershell
python ./server/scripts/setup.py
```

脚本将固定版本的 GameNetworkingSockets 和 vcpkg 放在 `server/deps/`，用 vcpkg 安装 GNS 需要的 C++ Protobuf，再构建 `server/out/bridge/Release/astra_native.dll` 并验证 Go 代码能编译。EnTT 由现有 CMake 逻辑下载到 `server/deps/sources/`，Go 模块使用 Go 自己的缓存。重复运行会复用已下载的依赖。vcpkg 在系统临时目录解包和编译。

已有源码或 vcpkg 安装时，可以通过 `--gns-source` 或 `--vcpkg-root` 指定路径。例如 `python ./server/scripts/setup.py --vcpkg-root C:/public/vcpkg`。

更新游戏协议后运行 `./network/generate.ps1`。默认使用本机 `protoc 36.2`，可通过 `-Protoc` 指定路径。Go 插件版本来自 `server/go.mod`。生成文件已随源代码保存。.NET 库使用 `Google.Protobuf 3.36.2`。

## 本地原型

正式宿主的网络轮询、权威 tick、移动与快照频率均可在启动 JSON 设置。每个玩法可以覆盖全局默认值。设置 `host.record_directory` 可启用每房独立回放录制，默认关闭。[启动配置与示例](CONFIGURATION.md)

MySQL 后端的运行方式、集成测试和 HTTP 入房契约见 [后端说明](BACKEND.md)。

在 `server` 目录运行 `go run ./cmd/arena`。示例在 `127.0.0.1:7000` 上开放 UDP，房间名是 `arena`，两位玩家分别使用开发票据 `local-player` 和 `local-player-2`。用 `-port 0` 选择动态端口，用 `-listen 0.0.0.0` 在局域网试玩，用 `-record out/arena.jsonl` 录制一场战斗。结束时用 Ctrl+C，让房间写入录制尾部。

本地原型在两端显式开启直连开发模式。这种连接使用 GNS 加密，允许未认证的对端身份。账号服通过 `-udp-ca` 启用严格模式，构建目录中的 GNS 源码副本允许已装载本地签名证书的监听器启动。运行参数与验收见 [公网部署](BACKEND.md#公网部署)。

Godot C# 项目引用 [Astra.Network.csproj](../../client/network/Astra.Network/Astra.Network.csproj)，首次连接前调用 `GameClient.LoadNativeLibrary(absoluteDllPath)`。在 Godot 编辑器里，可先将 DLL 放入项目的 `native` 目录，用 `ProjectSettings.GlobalizePath("res://native/astra_native.dll")` 取得路径。Windows 导出时，DLL 作为外部文件随程序交付。

主线程调用 `Connect("127.0.0.1:7000", "arena", "local-player"u8)` 并每帧调用 `Update(direction)`。本地模式使用 `new ClientOptions { AllowDirectIp = true }`。方向使用 `-1/0/1` 两轴，渲染从 `TryRenderLocal` 和 `TryRenderRemote` 取位置，地图一格为 1000 个逻辑单位。用 `TryQueueAction` 提交动作，在每帧 `Update` 之后读取 `Results` 和 `Events`。战斗事件 `1–4` 依次表示发起、命中、落空和击倒。

Arena 的动作 `1` 为近战，`2` 为增伤 Buff，`3` 为重开。客户端将快照的 `motion_revision` 作为四字节小端整数写入动作 payload。近战和增伤也接受空载荷。重开仅在 NPC 倒下或所有玩家倒下时受理。同一场演练的有效重开只执行一次，复原各角色状态并递增 `motion_revision`。玩家席位、连接和房间 tick 继续使用原来的状态。

`GameClient.Reconnect()` 会携带同一个席位的令牌，并重发当前客户端实例的未确认指令。`CopyResumeToken()` 可用于跨进程暂存席位凭证。网络事件供表现使用，断线之后由最新基线恢复状态。

新玩法通过 `WorldFactory` 接入权威模拟，使用 `Frame.Actors` 发布可见实体，使用 `Frame.Records` 发布离散状态。C# SDK 的 `RollbackBuffer` 和 `SnapshotTimeline` 可用于这些玩法自己的值。Go 的 `Command.ViewedActor` 和 `RecordHistory` 提供回溯读取，`ReplayPrefix` 可检查异常中断的录制。[协议与时序](../network/PROTOCOL.md) · [功能差距与验收](../network/QUALITY.md)

## 验证

在 `server` 目录运行 `go test ./netcode` 可以单独验证房间、队列、历史和重放，`go test ./...` 运行整个服务端模块的测试。安装 .NET SDK 后，在仓库根目录运行 `./server/scripts/test-network.ps1`。它会构建 C# 测试程序，使用独立的真实 UDP 端口，注入延迟、抖动和丢包，覆盖移动预测、长 RTT、房间流量静默、重连和房间隔离，并逐 tick 核对 C++ 战斗和自定义状态的录制结果。
