# 三维探索与场景流送

云桥试炼 `skyway` 是一张同房试玩地图。坡道通向桥面，桥下和桥面各有一个训练目标，东侧有高台和需要钥匙的宝箱。用大厅创建云桥房间，另一个账号按房间码加入。启用 `gameplay.enabled_modes` 里的 `skyway`，并用本次构建的 `astra_native.dll` 启动 Go 服务和 Godot 客户端。

| 操作 | 按键 |
| --- | --- |
| 移动 | WASD 或方向键 |
| 升高／降低 | 空格／C |
| 切换飞行和下落 | F |
| 攻击 | J |
| 拾取钥匙或检查宝箱 | E |

## 坐标、目录与八叉树

地图坐标以毫米为单位，Y 向上。角色坐标是体积底面的中心。地图声明包含区块 ID、三维包围盒、出生点、受保护体积和招式盒。场景文件按 `client/game/Worlds/<scenes>/<区块ID>.tscn` 打包。房间地图描述含场景组和地图修订，目录接口 `GET /v1/exploration/maps/{map}/{revision}/scenes` 返回同一修订下的区块 ID 与三维边界。 [地图声明](../../server/game/exploration/layouts.json) · [Godot 场景](../../client/game/Worlds/skyway-v1/)

八叉树位于 `simulation`。它保存三维包围盒和对象 ID，构建后可并发查询。跨分割面的体积留在共同的父节点，一次查询只返回一次。Go 用它索引区块、受保护区域和训练目标。C# 用同一个 C ABI 索引场景目录。已有项目 attcs/Octree 支持更多查询和几何类型，本项目选择以固定包围盒查询为范围，原生层的依赖与内存布局因此可以保持简单。 [原生八叉树](../../simulation/src/octree.cpp) · [attcs/Octree](https://github.com/attcs/Octree)

## 移动与玩法裁决

普通移动采用客户端解算结果。Godot 的 `CharacterBody3D` 以胶囊体处理走路、斜坡、桥板、落地和飞行碰撞。客户端每个发送周期上报本地求解后的绝对位置。服务端以房间 tick 消费每席最新位置，验证角色体积是否在地图边界内，并检查从上次认可位置到新位置的路径是否穿过无权进入的体积。拒绝时回传上次认可的位置，客户端凭位置包的确认序号应用纠正。 [三维开放世界的移动决策](../server/ARCHITECTURE.md#三维开放世界的移动归属)

宝库的检查使用角色体积的扫掠包围盒，连路径两端都在库外的穿越也会拒绝。钥匙和开箱在房间权威侧按席位处理，开箱时复核钥匙、位置和已领取标记。房间检查点保存钥匙和领取结果，新的入场席位从角色存档恢复坐标并用当前地图校验。坐标落在受保护位置时从地图营地进入。

宝库拒绝通行时，房间按席位采样并异步保存实际裁决。运营台可按房间查询。Godot 把看到的位置纠偏保存在本地，回大厅时补报供核对。 [查看云桥保护区拒绝](../server/PLATFORM_EVENTS.md#云桥保护区拒绝)

战斗采用竖直圆柱体受击范围。招式可配置一个或多个局部轴对齐盒、伤害和冷却。云桥的招式按四个水平朝向放置，由八叉树查候选，C++ 用高度重叠和水平圆与矩形的最近距离裁决。一次招式的多个盒重叠同一敌人只计一次伤害。地面与桥面可在同一网络视野，高度仍参与命中。云桥还检查未解锁宝库的逻辑体积是否挡住这次攻击。普通桥板承担客户端通行碰撞。 [空间几何](../../simulation/src/spatial.cpp) · [权威房间](../../server/game/native/spatial_expedition.go)

## 区块、NPC 和网络视野

| 系统 | 选择范围 | 生命周期 |
| --- | --- | --- |
| Godot 场景 | 角色周围的绘制范围与朝速度方向的前方范围 | 后台读取 `PackedScene`，优先安装运动经过的区块，每帧分批入树。边缘保留 1.5 秒。脚下和下一位置需要的区块就绪后才继续本地步进。 |
| 权威房间 | 已认可的位置附近与短期移动方向形成的查询体积 | 路径取得区块数据，附近训练目标才进入活动集合。多人重叠需求同一份。宽限到期释放活动和预热状态，受伤与击败结果保留到本房间结束。 |
| 网络 AOI | 房间平面九宫格和地图配置的垂直高度范围 | 快照用已认可的 XYZ 选候选。队友在高空飞远就退出高频视野。客户端沿用权威快照的插值时钟，对 XYZ 一起插值。 |

布置新场景时，区块边界应覆盖其所有本地碰撞和主要可见网格。区块边界可以重叠，八叉树仍按包围盒查询。Godot 在后台资源读取完成后分批实例化场景。飞行角色的速度预取与地面玩家的近距离活动都从自己的位置产生，预取范围由地图尺寸和装载时间共同决定。 [Godot 后台加载](https://docs.godotengine.org/en/stable/tutorials/io/background_loading.html)

## 验收命令

```powershell
ctest --test-dir simulation/out/build/windows-vs2026 -C Release --output-on-failure
simulation/out/build/windows-vs2026/Release/astra_sim_spatial_tests.exe --benchmark

$env:ASTRA_TEST_GODOT_EXE = 'C:/public/Godot_v472/Godot_v4.7.2-stable_mono_win64_console.exe'
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --client -- ./game/native -run '^(TestSpatialExpedition|TestPostgresSkyway)' -v
```

原生测试对照线性扫描检查查询结果，覆盖分割面、重叠高度、擦边命中和禁入区域的连续扫掠。Go 原生联测验收不同高度的招式、热点搬移、多人权限、冷区状态和检查点。真实 GNS 客户端验收场景目录、坐标确认和跨越宝库时的纠偏。两个实际 Godot 场景分别走桥面和桥下，在同一房间中攻击，随后一人起飞跨区、释放已离开的营地场景并降落到高台。

Windows x64 Release 的局部查询基准放入 32,769 个包围盒，对 129 个查询体积重复测量。两种方法返回的候选完全相同，八叉树平均约 0.20 微秒每次，线性扫描约 13.5 微秒每次。完整的两席场景用例走实际 Godot、GNS 和 PostgreSQL。
