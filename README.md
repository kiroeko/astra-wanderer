# Astra Wanderer

Astra Wanderer 是一个开发中的 2D 开放世界多人角色扮演游戏。当前原型聚焦即时战斗，已在 Windows x64 上验证玩家与 NPC 的对打、UDP 状态同步以及 Godot C# 接入。

## 仓库目录

| 目录 | 职责 |
| --- | --- |
| [`simulation/`](simulation/) | 客户端与服务端共用的 C++20 游戏规则库。负责角色属性、Buff、NPC 行为树、移动和战斗结算。 |
| [`server/`](server/) | Go 服务端。维护房间、会话、权威 tick、指令确认和战斗录制。`server/bridge/` 把模拟库和 GameNetworkingSockets 构建成两端都可加载的 `astra_native.dll`。 |
| [`client/`](client/) | Godot C# 客户端代码。目前包含联网库和测试，负责发送输入、本机移动预测、权威校正和远端插值。 |
| [`network/`](network/) | 两端共用的 Protobuf v1 消息定义、时序约定和代码生成脚本。Go 和 C# 的消息类型从同一份协议生成。 |

客户端通过 UDP 发送输入。Go 房间按 tick 调用 C++ 模拟，再向客户端发送权威快照和战斗事件。客户端同时用共享的 C++ 位移规则预测本机角色。

## 构建与运行

1. 按 [Windows x64 构建说明](server/README.md#windows-x64-构建) 生成 `astra_native.dll`。
2. 在仓库根目录运行 `./server/test-network.ps1`，验证 Go 与 C# 的真实 UDP 链路。
3. 在 `server/` 目录运行 `go run ./cmd/arena`，启动本地对打房间。连接参数和 Godot 接入步骤见 [本地原型](server/README.md#本地原型)。

C++ 对打原型每房间有一名玩家和一个 NPC。Go 房间框架已验证八个玩家席位。

进一步了解 [模拟库](simulation/README.md) 和 [网络协议与时序](network/PROTOCOL.md)。
