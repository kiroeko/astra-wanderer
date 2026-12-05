# Astra 游戏服务端

通用游戏服务以独立 Go 模块放在 `server/platform`。项目模块 `server` 装配平台和 `server/game` 的玩法。Godot C# 客户端与 Go 宿主使用同一份网络 Protobuf，战斗属性有单独的玩法协议。Windows x64 及 Linux amd64、arm64 宿主加载包含 GNS 传输与共享 C++ 模拟的同架构原生库。[网络协议](../../network/astra/v1/network.proto) · [战斗载荷](../../network/astra/game/v1/combat.proto) · [依赖方向](SCHEDULING.md)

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
| [platform/](../../server/platform/) | 独立 Go 模块。[核心层](../../server/platform/core/)含房间循环、同步、GNS 和持久队列，[通用领域](../../server/platform/services/)各自维护规则和存取，[平台后端](../../server/platform/backend/)装配 HTTP、PostgreSQL 和跨域事务。 |
| [game/](../../server/game/) | [玩法目录](../../server/game/catalog/) 注册模式、角色模板和默认规则。游戏侧维护存档映射、结算、领取、传送和游戏表。子目录维护 [战斗数据](../../server/game/combat/)、[探索规则](../../server/game/exploration/)、[农场](../../server/game/farm/) 及 [C++ 模拟适配](../../server/game/native/)。 |
| [cmd/](../../server/cmd/) | `astra` 组合平台和游戏，执行配置检查、迁移、开服和回放。`arena`、`playtest` 提供本地演练入口。 |
| [examples/](../../server/examples/) | 独立竞速服和纯 Go 对战示例，用于从空库验证模块接入和复用房间引擎。[装配指南](MODULES.md) |
| [bridge/](../../server/bridge/) | 产品 CMake 入口将 [GNS C 接口](../../server/platform/core/gns/bridge/) 和 [模拟 C 接口](../../server/game/native/bridge/) 装配为 Windows 的 `astra_native.dll` 或 Linux 的 `libastra_native.so`。 |
| [configs/](../../server/configs/) | 正式宿主的启动配置示例与本机私有文件。 |
| [scripts/](../../server/scripts/) | 依赖安装、原生构建、联网测试、临时 PostgreSQL 验收与备份脚本。 |
| [docs/server/](./) | [启动和运行配置](CONFIGURATION.md)、[后端部署与运营](BACKEND.md)、[持久数据格式](DATA.md)、[回放工具](REPLAY.md)、[能力对照与验收](CAPABILITIES.md)。 |
| `deps/` · `out/` | 本机初始化下载的第三方依赖，以及构建、测试、打包产生的文件。 |

游戏规则由玩法需求维护。首版服务端设计说明存档、房间和接口的职责。当前实现与规则的差异、复现证据和验收条件都在服务端实现差异清单中。[玩法需求](../requirements/README.md) · [首版玩法服务端设计](GAMEPLAY_DESIGN.md) · [服务端实现差异清单](REQUIREMENTS_GAPS.md)

## 服务端和登录接口

调用方通过 `NewServer` 设置验票回调。应用服务可在运行时调用 `AddRoom` 和 `RemoveRoom` 开关房间，并决定谁有权执行这些操作。每个房间取得自己的 `World`、初始数据、tick 和 epoch。验票回调返回 `Admission`，含稳定的玩家身份和可选的角色初始数据。验票使用内存数据或本地校验签名，避免阻塞处理其他连接的网络循环。

账号、房间成员关系和角色存档可由登录与角色服务持久化到 PostgreSQL。应用层提前读取存档，经由验票回调将角色数据交给房间。新席位的 `SeatChange.Initial` 携带这份数据，录制也包含它。房间级初始数据交给世界工厂。当前房间与重连席位保存在进程内，整局重放可写文件。

`World.Step` 接收这一 tick 的玩家进出、每个角色的持续移动方向、一次性指令及只读历史接口。房间框架默认支持八个席位。C++ `Arena` 适配器支持两个玩家席位与一个共享 NPC。当所有席位都失效后，下一位玩家加入时从一场新的对打开始。每房间使用独立的世界工厂结果。具体类型、状态和事件见 [网络协议与时序](../network/PROTOCOL.md)。

玩法可用 `RoomOptions.Plugins` 组合房间生命周期钩子与动作校验，每间房取得独立的插件实例。[房间插件约定](ROOM_PLUGINS.md)

## Windows x64 构建

准备 Python 3.10 及以上、Git、Go 1.26 及以上、VS 2026 C++ 工具链和支持 `Visual Studio 18 2026` 生成器的 CMake。在仓库根目录运行一次初始化脚本。

```powershell
python ./server/scripts/setup.py
```

脚本将固定版本的 GameNetworkingSockets 和 vcpkg 放在 `server/deps/`，用 vcpkg 安装 GNS 需要的 C++ Protobuf，再构建 `server/out/bridge/Release/astra_native.dll` 并验证 Go 代码能编译。EnTT 由现有 CMake 逻辑下载到 `server/deps/sources/`，Go 模块使用 Go 自己的缓存。重复运行会复用已下载的依赖。vcpkg 在系统临时目录解包和编译。

已有源码或 vcpkg 安装时，可以通过 `--gns-source` 或 `--vcpkg-root` 指定路径。例如 `python ./server/scripts/setup.py --vcpkg-root C:/public/vcpkg`。

更新游戏协议后运行 `./network/generate.ps1`。默认使用本机 `protoc 36.2`，可通过 `-Protoc` 指定路径。Go 插件版本来自 `server/go.mod`。生成文件已随源代码保存。.NET 库使用 `Google.Protobuf 3.36.2`。

## Linux 构建

在 Linux amd64 或 arm64 主机的 shell 中准备 Python 3.10 及以上、Git、Go 1.26 及以上、CMake 3.28 及以上、Ninja、C/C++20 工具链以及 Protobuf 和 OpenSSL 开发包。Debian 或 Ubuntu 可安装 `build-essential cmake ninja-build pkg-config protobuf-compiler libprotobuf-dev libssl-dev`。在仓库根目录执行以下命令。

```sh
python3 -B server/scripts/setup.py
cd server
"./out/linux-$(go env GOHOSTARCH)/astra" check-config
```

脚本根据宿主架构把 Go 程序和 `libastra_native.so` 放在 `server/out/linux-amd64/` 或 `server/out/linux-arm64/`。CMake 使用对应的 `server/out/bridge/linux-<架构>/`，Windows 和 Linux 可共用下载到 `server/deps/` 的固定版本 GNS 和 EnTT 源码。已有 GNS 源码可通过 `--gns-source` 指定。部署机器需要与产物匹配的 OpenSSL 和 C++ Protobuf 运行库，可以用 `ldd` 核对。需要把源码包交给另一种架构的机器构建时，可以指定目标架构打包。[Compose 部署包](DOCKER.md#生成部署压缩包)

运行 `python3 -B server/scripts/test_postgresql.py --redis` 可用当前原生库执行 Go 回归。脚本通过 Docker 启动临时 PostgreSQL 和 Redis。权威房间测试覆盖真实 UDP、两人战斗、探索八席、重连与弱网。正式启动使用相同的 v1 JSON。[Linux 部署命令](BACKEND.md#运行持久化后端)

## 本地原型

正式宿主的网络轮询、权威 tick、移动与快照频率均可在启动 JSON 设置。每个玩法可以覆盖全局默认值。设置 `host.record_directory` 可启用每房独立回放录制，默认关闭。[启动配置与示例](CONFIGURATION.md)

PostgreSQL 后端的运行方式、集成测试和 HTTP 入房契约见 [后端说明](BACKEND.md)。

在 `server` 目录运行 `go run ./cmd/arena`。示例在 `127.0.0.1:7000` 上开放 UDP，房间名是 `arena`，两位玩家分别使用开发票据 `local-player` 和 `local-player-2`。本地演练启用与正式宿主相同的 GNS 分流及默认发送预算。用 `-port 0` 选择动态端口，用 `-listen 0.0.0.0` 在局域网试玩，用 `-record out/arena.jsonl` 录制一场战斗。结束时用 Ctrl+C，让房间写入录制尾部。

本地原型在两端显式开启直连开发模式。这种连接使用 GNS 加密，允许未认证的对端身份。账号服通过 `-udp-ca` 启用严格模式，构建目录中的 GNS 源码副本允许已装载本地签名证书的监听器启动。运行参数与验收见 [公网部署](BACKEND.md#公网部署)。

Godot C# 项目引用 [Astra.Network.csproj](../../client/network/Astra.Network/Astra.Network.csproj)，首次连接前调用 `GameClient.LoadNativeLibrary(absoluteDllPath)`。在 Godot 编辑器里，可先将 DLL 放入项目的 `native` 目录，用 `ProjectSettings.GlobalizePath("res://native/astra_native.dll")` 取得路径。Windows 导出时，DLL 作为外部文件随程序交付。

主线程调用 `Connect("127.0.0.1:7000", "arena", "local-player"u8)` 并每帧调用 `Update(direction)`。本地模式使用 `new ClientOptions { AllowDirectIp = true }`。方向使用 `-1/0/1` 两轴，渲染从 `TryRenderLocal` 和 `TryRenderRemote` 取位置，地图一格为 1000 个逻辑单位。用 `TryQueueAction` 提交动作，在每帧 `Update` 之后读取 `Results` 和 `Events`。战斗事件 `1–4` 依次表示发起、命中、落空和击倒。

Arena 的动作 `1` 为近战，`2` 为增伤 Buff，`3` 为重开。客户端将快照的 `motion_revision` 作为四字节小端整数写入动作 payload。近战和增伤也接受空载荷。重开仅在 NPC 倒下或所有玩家倒下时受理。同一场演练的有效重开只执行一次，复原各角色状态并递增 `motion_revision`。玩家席位、连接和房间 tick 继续使用原来的状态。

`GameClient.Reconnect()` 会携带同一个席位的令牌，并重发当前客户端实例的未确认指令。`CopyResumeToken()` 可用于跨进程暂存席位凭证。网络事件供表现使用，断线之后由最新基线恢复状态。

新玩法通过 `WorldFactory` 接入权威模拟，使用 `Frame.Actors` 发布可见实体，使用 `Frame.Records` 发布离散状态。C# SDK 的 `RollbackBuffer` 和 `SnapshotTimeline` 可用于这些玩法自己的值。Go 的 `Command.ViewedActor` 和 `RecordHistory` 提供回溯读取，`ReplayPrefix` 可检查异常中断的录制。[协议与时序](../network/PROTOCOL.md) · [功能差距与验收](../network/QUALITY.md)

## 验证

在仓库根目录执行 `go -C server/platform test ./...` 验证平台模块，执行 `go -C server test ./...` 验证项目游戏与宿主。只验证房间、队列、历史和重放时使用 `go -C server/platform test ./core/netcode`。安装 .NET SDK 后，在仓库根目录运行 `./server/scripts/test-network.ps1`。它会构建 C# 测试程序，使用独立的真实 UDP 端口，注入延迟、抖动和丢包，覆盖移动预测、长 RTT、房间流量静默、重连和房间隔离，并逐 tick 核对 C++ 战斗和自定义状态的录制结果。
