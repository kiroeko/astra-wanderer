# Godot 客户端

打开 `project.godot` 即可查看港湾演武场。客户端用 Godot 4.7.2 .NET，游戏场景、HUD 和角色动画资源都可以在编辑器里修改。

## 本地试玩

启动 [MySQL 后端](../../server/BACKEND.md#运行持久化后端) 后，在客户端连接页选择「账号大厅」。注册或登录，创建并选择角色，再进入列表中的房间。两位玩家也可以使用同一个房间编号。断线时保留「重新连接」，点「离开」则释放席位。设置 `ASTRA_BACKEND_URL` 或提供 `--backend=http://127.0.0.1:7080` 可以在启动时打开账号大厅。

先按 [服务端构建说明](../../server/README.md#windows-x64-构建) 生成 `astra_native.dll`。试玩脚本从仓库根目录运行。

```powershell
./client/run-arena.ps1
```

脚本构建并导入客户端，为本次试玩启动一个本地 UDP 房间，然后打开游戏窗口。点击「进入房间」即可开始。用 `-Godot <console.exe 的路径>` 可指定 Godot 安装位置。

也可以单独启动服务端，再启动两个客户端。使用默认的 `127.0.0.1:7000` 和 `arena`，入房票据留空即可自动选空席。也可填写 `local-player` 或 `local-player-2` 指定玩家。客户端从当前仓库的原生构建目录、项目的 `native/` 目录或 `ASTRA_NATIVE_DLL` 指定的位置加载 DLL。

| 操作 | 输入 |
| --- | --- |
| 八方向移动 | WASD 或方向键 |
| 近战 | 空格、J 或「近战」按钮 |
| 增伤 | Q 或「增伤」按钮 |
| 结算后重开 | R 或「再来一场」按钮 |
| 离开和重连 | 右上角「离开」，再点击「重新连接」 |

位置预测与远端插值由 `Astra.Network` 处理。两位玩家各有 200 点初始生命，攻击结算到同一个 NPC。生命值、命中和胜负以服务端状态为准。NPC 追击最近的存活玩家，倒下后可以在队友的视角继续观战。击倒 NPC 或两位玩家都倒下后，任一玩家可以在结算面板重开，原房间的生命、位置、Buff 和攻击状态会一起复原。

## Windows 试玩包

安装对应 Godot 4.7.2 .NET 的 Windows x64 导出模板并构建原生库后，在仓库根目录运行 `./client/export-playtest.ps1`。脚本在 `client/out/` 输出试玩目录和 ZIP，包含 Godot 客户端、Go 服务端、原生库、运行库以及试玩启动器。[Godot Windows 导出说明](https://docs.godotengine.org/en/stable/tutorials/export/exporting_for_windows.html)

新版打包成功后会自动清理旧版试玩目录和 ZIP。正在运行的版本会在退出后的下一次清理时删除。运行 `./client/export-playtest.ps1 -CleanOnly` 可以单独清理。

同机试玩时解压完整目录，再双击 `AstraPlaytest.exe`。它会同时打开两个已进房的窗口，关闭两个窗口后结束本地服务端。局域网试玩可以让一台电脑运行 `AstraArenaServer.exe -listen 0.0.0.0 -port 7000`，双方各启动 `AstraWanderer.exe`，用主机局域网地址加入 `arena` 房间。票据留空即可自动选席。

## UI 和角色

- `Arena.tscn` 保存地图、两个角色和摄像机。
- `ArenaHud.tscn` 与 `ArenaTheme.tres` 保存连接面板、血条、技能按钮与各状态的样式。
- `art/MarinFrames.tres` 把玛琳的透明 PNG 切成八方向的站姿。后续可在同一资源中添加逐帧走路动画。

素材路径、生成提示词和走路帧的接入约定见 [演武场素材说明](art/README.md)。

## 林地探索

在账号大厅的玩法选择中可以创建「林地探索」房间。八人可在同一张地图移动，近战键攻击当前最近的可见守卫。倒下后按 R 返回营地。港湾演练继续提供原有的双人对练和重开流程。
