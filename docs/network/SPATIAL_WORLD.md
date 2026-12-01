# 三维探索与场景流送

云桥试炼 `skyway` 是一张同房试玩地图。坡道通向桥面，桥下和桥面各有一个训练目标。东侧有高台、需要钥匙的宝箱和一口通往地下训练室的竖井，井口约在 X=22.5 米、Z=−8 米。用大厅创建云桥房间，另一个账号按房间码加入。启用 `gameplay.enabled_modes` 里的 `skyway`，并用本次构建的 `astra_native.dll` 启动 Go 服务和 Godot 客户端。

| 操作 | 按键 |
| --- | --- |
| 移动 | WASD 或方向键 |
| 升高／降低 | 空格／C |
| 切换飞行和下落 | F |
| 攻击 | J |
| 拾取钥匙或检查宝箱 | E |

## 坐标、目录与八叉树

地图坐标以毫米为单位，Y 向上。角色坐标是体积底面的中心。地表瓦片的三维包围盒覆盖实际地形起伏，桥、高台和洞窟可以占据同一水平位置的不同高度。区块的包围盒可以重叠，区块 ID 全图唯一。细节场景按 `client/game/Worlds/<scenes>/<区块ID>.tscn` 打包。房间地图描述含场景组和地图修订，`GET /v1/exploration/maps/{map}/{revision}/scenes` 返回同修订的区块、空间范围、预取连接和地形配置。 [地图声明](../../server/game/exploration/layouts.json) · [Godot 场景](../../client/game/Worlds/skyway-v1/)

八叉树位于 `simulation`。它保存三维包围盒和对象 ID，构建后可并发查询。跨分割面的体积留在共同的父节点，一次查询只返回一次。Go 用它查有玩法内容的块、触发体积、受保护区域和训练目标。C# 用同一 C ABI 查客户端的场景及预取目录。 [原生八叉树](../../simulation/src/octree.cpp)

## 移动与玩法裁决

普通移动采用客户端解算结果。Godot 的 `CharacterBody3D` 以胶囊体处理走路、斜坡、桥板、落地和飞行碰撞。客户端每个发送周期上报本地求解后的绝对位置。服务端以房间 tick 消费每席最新位置，验证角色体积是否在地图边界内，并检查从上次认可位置到新位置的路径是否穿过无权进入的体积。拒绝时回传上次认可的位置，客户端凭位置包的确认序号应用纠正。 [三维开放世界的移动决策](../server/ARCHITECTURE.md#三维开放世界的移动归属)

宝库的检查使用角色体积的扫掠包围盒，连路径两端都在库外的穿越也会拒绝。钥匙和开箱在房间权威侧按席位处理，开箱时复核钥匙、位置和已领取标记。房间检查点保存钥匙和领取结果，新的入场席位从角色存档恢复坐标并用当前地图校验。坐标落在受保护位置时从地图营地进入。

宝库拒绝通行时，房间按席位采样并异步保存实际裁决。运营台可按房间查询。Godot 把看到的位置纠偏保存在本地，回大厅时补报供核对。 [查看云桥保护区拒绝](../server/PLATFORM_EVENTS.md#云桥保护区拒绝)

战斗采用竖直圆柱体受击范围。招式可配置一个或多个局部轴对齐盒、伤害和冷却。云桥的招式按四个水平朝向放置，由八叉树查候选，C++ 用高度重叠和水平圆与矩形的最近距离裁决。一次招式的多个盒重叠同一敌人只计一次伤害。地面与桥面可在同一网络视野，高度仍参与命中。云桥还检查未解锁宝库的逻辑体积是否挡住这次攻击。普通桥板承担客户端通行碰撞。 [空间几何](../../simulation/src/spatial.cpp) · [权威房间](../../server/game/native/spatial_expedition.go)

## 地形细节与距离雾

| 级别 | 加载方式 |
| --- | --- |
| 全图概览 | `terrain.overview_scene` 提供常驻的低成本地表。用区块 ID 命名根节点的直接子节点，较细的同区块场景就绪后自动隐藏对应概览片。 |
| 区域代理 | 区块可通过 `proxy_scene` 提供只有视觉网格的简化场景。角色处在 `terrain.proxy` 范围时按需读取。 |
| 近处细节与碰撞 | `terrain.detail` 是近处可加载完整场景的范围。基于角色速度向前预取 `lookahead_ms`，同时优先准备脚下和下一步需要的碰撞。 |

`horizontal` 是平面半径，`below` 和 `above` 分别是向下和向上的距离。三者以毫米填写。`retain_ms` 让已经就绪的细节在玩家离开后多保留一段时间，降级时等代理就绪再切换。概览和区域代理都只提供视觉，下一步所需的完整场景准备好后才继续本地移动。`fog_start` 和 `fog_end` 控制从相机算起的距离雾，云桥设为 22 米和 55 米。场景在后台读取并分批入树。 [Godot 后台加载](https://docs.godotengine.org/en/4.7/tutorials/io/background_loading.html) · [Godot 距离雾](https://docs.godotengine.org/en/4.7/tutorials/3d/environment_and_post_processing.html#fog)

## 计算驻留

地图的 `residency.active` 和 `residency.warm` 分别控制正常计算和预热的范围。预热范围沿认可的移动方向延伸 `lookahead_ms`，`lead_limit` 限制最大延伸距离。地图上的 `prefetch_links` 可用三维 `trigger` 和可选 `from_area` 指定何时预热一组具名 `chunks`，适用于洞口、井道、楼梯或传送点。这个连接同时给 Godot 提供细节加载请求。

| 状态 | 房间中的工作 |
| --- | --- |
| 激活 | 有玩家的有效计算范围覆盖可交互对象时，在房间 tick 中发布对象并处理玩法。多人需求合并，一个守卫只有一份状态。 |
| 预热 | 来自移动前方、入口连接或刚退出的活跃区，准备对象状态。守卫保持等待，不参与战斗或同步。 |
| 休眠 | 最后一个来源离开后，先等 `active_grace_ms`，然后等 `warm_grace_ms`，释放运行时状态。有变化的血量等结果继续保留在房间中。 |

封闭空间用 `areas` 定义带唯一 ID 的三维范围，`chunks[].area` 把内容归入指定空间。每个 `areas[]` 可以覆盖整套 `residency`，独立设置计算距离、预热距离和两个宽限时间。时间根据房间 tick 频率换算。玩家经过洞顶，洞内守卫可以继续休眠。到达入口的触发范围时才预热，进入洞窟后再激活。洞里有另一名玩家时，他自己的需求会让该区继续运行。 [房间驻留实现](../../server/game/native/spatial_residency.go)

## 三维网络 AOI

平面网格按 `record_grid.cell_size` 分桶，并根据 `network_interest.horizontal` 推导要查的格子数。房间再用实际的水平圆形距离、上下高度范围与空间标识过滤候选。封闭区域以认可的 XYZ 决定归属，进入后仍留在同一个房间。开敞的桥面、地面和高台可以共享空间，楼层是否互相可见由距离条件决定。客户端沿用快照时钟对 XYZ 一起插值。 [可见性判定](../../server/game/exploration/spatial.go)

## 验收命令

```powershell
ctest --test-dir simulation/out/build/windows-vs2026 -C Release --output-on-failure
simulation/out/build/windows-vs2026/Release/astra_sim_spatial_tests.exe --benchmark

$env:ASTRA_TEST_GODOT_EXE = 'C:/public/Godot_v472/Godot_v4.7.2-stable_mono_win64_console.exe'
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --client -- ./game/native ./game/exploration -run '^(TestSpatialExpedition|TestPostgresSkyway|TestSpatialInterest)' -v
```

原生测试覆盖分割面、重叠高度、擦边命中和禁入区域的连续扫掠。Go 验收圆形视野跨格、洞窟预热、两名玩家的需求合并、激活到休眠以及检查点。两个 Godot 客户端走桥上和桥下并攻击本层目标，一人飞到高台，核对营地细节降级为代理，再从地表通过预热好的竖井降落到洞窟，最后飞回地面。全图概览、距离雾和原有宝库裁决也在同一验收中检查。

Windows x64 Release 的局部查询基准放入 32,769 个包围盒，对 129 个查询体积重复测量。两种方法返回的候选完全相同，八叉树平均约 0.20 微秒每次，线性扫描约 13.5 微秒每次。完整的两席场景用例走实际 Godot、GNS 和 PostgreSQL。
