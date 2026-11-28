# Astra Wanderer

Astra Wanderer 是一个开发中的 2D 开放世界多人角色扮演游戏。Windows x64 客户端可进入双人港湾演练、八人林地探索和共耕农场。角色、持久世界与资产保存在 MySQL，游戏内可使用好友、聊天、交易、公会和赛事。

## 仓库目录

| 目录 | 职责 |
| --- | --- |
| [`simulation/`](simulation/) | 客户端与服务端共用的 C++20 游戏规则库。负责角色属性、Buff、NPC 行为树、移动和战斗结算。 |
| [`server/`](server/) | Go 服务端。维护房间、会话、权威 tick、指令确认和战斗录制。`server/bridge/` 把模拟库和 GameNetworkingSockets 构建成两端都可加载的 `astra_native.dll`。 |
| [`client/`](client/) | Godot 游戏客户端与 C# 联网库。包含演武场、角色素材、HUD，以及本机预测、权威校正和远端插值。 |
| [`network/`](network/) | 两端共用的 Protobuf v1 消息定义、时序约定和代码生成脚本。Go 和 C# 的消息类型从同一份协议生成。 |
| [`admin/`](admin/) | 独立的 React 运营台。管理账号和房间，查询角色存档、资产流水、奖励收据与运行指标。 |

客户端通过 UDP 发送输入。Go 房间按 tick 调用 C++ 模拟，再向客户端发送权威快照和战斗事件。客户端同时用共享的 C++ 位移规则预测本机角色。

## 构建与运行

1. 运行 `python ./server/scripts/setup.py` 下载服务端依赖并构建 `astra_native.dll`。 [Windows x64 构建说明](server/README.md#windows-x64-构建)
2. 在仓库根目录运行 `./server/test-network.ps1`，验证 Go 与 C# 的真实 UDP 链路。
3. 在仓库根目录运行 `./client/run-arena.ps1`，启动服务端和 Godot 客户端。操作说明见 [本地试玩](client/game/README.md#本地试玩)。

运行 `./client/export-playtest.ps1` 生成 Windows 双人试玩包。包内的 `AstraPlaytest.exe` 会启动一个房间和两个窗口。需要 Godot 4.7.2 .NET 的 Windows 导出模板。[试玩与导出说明](client/game/README.md)

多人账号服的启动、双向 GNS 认证、MySQL 恢复和完整验收见 [持久化后端](server/BACKEND.md)。

进一步了解 [模拟库](simulation/README.md)、[网络协议与时序](network/PROTOCOL.md)、[持久化后端](server/BACKEND.md)、[服务端功能对照与验收](server/CAPABILITIES.md) 和 [运营台](admin/README.md)。
