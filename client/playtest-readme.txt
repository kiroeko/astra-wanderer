Astra Wanderer 双人演武场

同一台电脑
解压完整文件夹，双击 AstraPlaytest.exe。它会启动一个本地 UDP 房间，并打开两个已入房的游戏窗口。切换窗口就能分别操作两位玩家。退出两个窗口后，试玩服务端也会关闭。
手动启动 AstraArenaServer.exe 后，也可以打开两个 AstraWanderer.exe，地址和房间用默认值，入房票据留空，再分别点击「进入房间」。

两台电脑在同一个局域网
主机在解压目录运行 .\AstraArenaServer.exe -listen 0.0.0.0 -port 7000。
两台电脑各打开 AstraWanderer.exe，输入主机局域网 IP 和端口，例如 192.168.1.20:7000。房间名为 arena。票据留空会自动选席，也可填写 local-player 或 local-player-2 指定玩家。如果 Windows 防火墙询问，给主机上的 UDP 试玩服务端放行专用网络。

WASD 或方向键移动。空格或 J 近战。Q 增伤。
两位玩家各有 200 点生命，一起攻击同一个演武人偶。胜负结算后，任一玩家点击「再来一场」或按 R，就能在原房间一起开始下一场。

第三方组件
Godot Engine — https://godotengine.org/license/
Godot 第三方版权记录 — https://github.com/godotengine/godot/blob/4.7.2-stable/COPYRIGHT.txt
GameNetworkingSockets — https://github.com/ValveSoftware/GameNetworkingSockets
EnTT — https://github.com/skypjack/entt
Protocol Buffers — https://github.com/protocolbuffers/protobuf
