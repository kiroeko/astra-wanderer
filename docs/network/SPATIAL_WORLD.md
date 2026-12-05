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

地图坐标以毫米为单位，Y 向上。角色坐标是体积底面的中心。地表瓦片的三维包围盒覆盖实际地形起伏，桥、高台和洞窟可以占据同一水平位置的不同高度。地形块和计算区域各有自己的 ID 与包围盒。一块地表可以覆盖多个计算区域，一场遭遇也可以跨越几个场景块。细节场景按 `client/game/Worlds/<scenes>/<区块ID>.tscn` 打包。房间地图描述含场景组和发布修订，`GET /v1/exploration/maps/{map}/{revision}/scenes` 只返回该修订的地形配置和场景目录。 [地图声明](../../server/game/exploration/layouts.json) · [Godot 场景](../../client/game/Worlds/skyway-v1/)

八叉树位于 `simulation`。它保存三维包围盒和对象 ID，构建后可并发查询。跨分割面的体积留在共同的父节点，一次查询只返回一次。Go 用它查有玩法内容的块、触发体积、受保护区域和训练目标。C# 用同一 C ABI 查客户端的场景及预取目录。 [原生八叉树](../../simulation/src/octree.cpp)

## 移动与玩法裁决

普通移动采用客户端解算结果。Godot 的 `CharacterBody3D` 以胶囊体处理走路、斜坡、桥板、落地和飞行碰撞。客户端每个发送周期上报本地求解后的绝对位置。服务端以房间 tick 消费每席最新位置，验证角色体积是否在地图边界内，并检查从上次认可位置到新位置的路径是否穿过无权进入的体积。拒绝时回传上次认可的位置，客户端凭位置包的确认序号应用纠正。 [三维开放世界的移动决策](../server/ARCHITECTURE.md#三维开放世界的移动归属)

宝库的检查使用角色体积的扫掠包围盒，连路径两端都在库外的穿越也会拒绝。钥匙和开箱在房间权威侧按席位处理，开箱时复核钥匙、位置和已领取标记。房间检查点保存钥匙和领取结果，新的入场席位从角色存档恢复坐标并用当前地图校验。坐标落在受保护位置时从地图营地进入。

宝库拒绝通行时，房间按席位采样并异步保存实际裁决。运营台可按房间查询。Godot 把看到的位置纠偏保存在本地，回大厅时补报供核对。 [查看云桥保护区拒绝](../server/PLATFORM_EVENTS.md#云桥保护区拒绝)

战斗采用竖直圆柱体受击范围。地面与桥面可在同一网络视野，高度仍参与命中。云桥还检查未解锁宝库的逻辑体积是否挡住这次攻击。普通桥板承担客户端通行碰撞。

### 近战命中

`spatial.attacks` 中每个招式配置 `boxes`、伤害和冷却。命中箱以毫米填写，局部 +Z 朝前。省略 `sweep` 时，出招所在 tick 检测所有局部盒覆盖的固定范围。配置 `sweep` 时，每个采样点给出出招后的 `at_ms` 与局部 `offset`，命中箱沿这些采样点平移。首个采样时间决定何时开始判定，最后一个采样时间结束判定。采样按时间递增排列，最多 64 个。例如横扫可以配置如下采样。

```json
{
  "sweep": [
    { "at_ms": 80, "offset": { "x": -900, "y": 0, "z": 0 } },
    { "at_ms": 220, "offset": { "x": 900, "y": 0, "z": 0 } }
  ]
}
```

服务端以出招时的位置与朝向放置轨迹，每 tick 扫过当步经过的体积。八叉树筛出可能接触的活跃目标，再检查盒与竖直圆柱的交叠，包含相邻位置之间的接触。扫掠期间切换角色仍由原施放者结算。离席或切到另一逻辑空间会结束该次近战扫掠。一次招式对同一目标只结算一次，跨 tick 和从检查点恢复沿用已命中的名单。[权威判定](../../server/game/native/spatial_strike.go) · [扫掠与回放回归](../../server/game/native/spatial_strike_test.go)

三维近战可用 `origin` 配置相对角色的出手点，省略时取半身高度。命中箱与守卫圆柱交叠后在交叠体取样。射线检查 `spatial.melee_blockers`、机关和保护体积。各目标独立结算，命中事件带实际伤害、攻击附加属性和输入序号。[固定范围几何](../../simulation/src/spatial.cpp) · [扫掠几何](../../server/game/spatial/geometry.go)

### 角色属性、守卫和投射物

三维近战用当前角色的有效攻击力和攻击距离修正策划招式。招式伤害乘以有效攻击力除以基准 10，命中盒的前后长度按有效攻击距离与基准 1,000 的比例调整。自有角色读取成长和装备，试用角色读取本趟确认的技能与属性。每个角色的每个动作单独计时，动作登记允许在剩余 150 毫秒内缓冲输入。近战动作发一字节朝向，值从 0 到 3 依次代表 +Z、+X、−Z 和 −X。

永久世界的活跃守卫可反击。默认一秒一次，基础伤害 8，攻击范围 900 毫米。守卫的 `strike` 配置 `damage`、`range` 和 `cooldown_ms`。可用 `aggro` 指定 `mode` 为 `proximity` 或 `retaliate`，设置 `radius`、`leash_radius` 和水平追击 `move_speed`。省略时按攻击范围加玩家圆柱半径主动锁定，守卫驻守原地。护区、机关和战斗阻挡体积限制追击。首个有效命中锁定遭遇数值，存活普通守卫丢失目标后回出生点并解除定档。世界 Boss 按仍在遭遇范围的参战者维持战斗。[Boss 遭遇](../server/PLAYER_WORLDS.md#关键遭遇和个人掉落)

三维地图用 `ranged_skills` 显式声明普通和蓄力投射物。瞄准负载是按 X、Y、Z 排列的三个小端有符号 32 位整数。需要 `requires_grant` 的动作由角色模板授予。服务端按配置的速度和寿命推进，命中伤害使用发射时的角色、属性及蓄力档位。守卫的圆柱和可选的 `spatial.projectile_blockers` 都做扫掠检测。受保护体积、尚未开启的机关和封闭逻辑空间边界也会拦截飞行。同一空间内的投射物可经过休眠区，服务器只对活跃守卫做命中裁决。箭经过时不会唤醒守卫。

近战与投射物动作可用 `hold` 配置蓄力。每档配置 `hold_ms`、`cooldown_ms` 和 `power_percent`，可为整个动作配置 `move_percent`。长按输入在常规瞄准负载后附一字节阶段，1 按下，2 更新瞄准，3 松开。近战的常规瞄准为一字节朝向。服务端到达第一档时锁定最后有效方向，以松开时的位置和最高已达档位出招。首档之前松开按点按配置出招。点按与蓄力共用动作编号及冷却，实际出招后按该次档位起算。到达最高档继续等待松开。投射物可用 `held_flight_ms` 为蓄力发射单独设置寿命。

快照的 `charges` 给出动作、按下 tick、当前档、下一档 tick 和移速百分比。平面地图对位移步长应用该百分比。三维地图把当前速度投影给客户端运动控制，沿用客户端提交姿态和服务端逻辑体积验收。切人或命中可通过私有事件 42 取消蓄力，载荷是小端无符号 32 位动作编号，并携带相应的按下序号。首版内容没有抗打断来源。后续地图可以开放 `spatial.charge_resistance`，由受信游戏逻辑按角色授予有期限的状态。状态仍有效且角色受击后存活时，保持原蓄力。

轨迹保存在 `spatial.projectiles` 的区域记录。键为十进制飞行编号，内容按小端依次为发射 tick、到期 tick（各 64 位）、发射坐标 XYZ、每 tick 位移 XYZ、所属席位、原施放角色（各 32 位）、动作序号（64 位）和技能编号（32 位）。跨水平格时，区域索引更新飞行所在格，轨迹基准沿用原值。停止时删除轨迹并发送事件 43，发给原施放席和停止位置的可见席位。事件内容依次为飞行编号（64 位）、停止 XYZ、原施放角色、命中目标（各 32 位）、一字节原因和一字节攻击附加属性。原因 1 表示被挡，2 表示命中，3 表示寿命结束或飞行被清理。事件的 `value` 是实际扣血。房间无需逐帧同步投射物坐标。[轨迹和扫掠实现](../../server/game/native/spatial_projectiles.go)

## 永久地图与安全落点

三维主地图可通过 `parent` 和双向的 `portals` 连接物理不相连的三维附属地图。传送门保留原有 X/Z 字段，用 `height` 和 `arrival_height` 配置交互点与到达点的高度。服务端在权威姿态上复核距离、高度、空间和逻辑遮挡，沿用持久的席位交接、回执和重试。同一玩家的出战队带上各角色血量和两图都有的技能冷却，冷却换算为目标房间频率。未松开的蓄力随离席取消。已射出的箭保留发射者和发射数值，在原图继续飞行、碰撞和结束。即使最后一席离开，原图也会把这段有限时长的飞行算完，并沿用原有守卫驻留规则。

`world_objects` 的 `height` 给出交互点高度，`opens_volume` 用 `min` 和 `max` 的 XYZ 配置共享机关关闭时的阻挡体积。激活的修订与机关回执在同一事务写入个人世界。宿主在下一个收到该修订的 tick 同时更新共享判定和可见状态。地图描述的 `mechanism_locations` 提供按机关键索引的 XYZ 放置位置，已有 `world_objects.graph` 同步活跃状态。机关规则、收集点前置条件和任务解锁都使用同一个世界存档。

`revival_points[].height` 设置三维信标高度。安全点按玩家、主世界保存地图键与 XYZ。房主与访客都用房间提交的角色位置记录安全点，条件包括存活、当前地图落点可用、附近怪物无法攻击该角色。普通过图后，宿主在目标角色的首个检查点写入到达的位置。续玩要使用安全落点时，先重验记录的地图与坐标，再尝试信标和世界起点。[世界存档与接口](../server/PLAYER_WORLDS.md) · [同世界过图联测](../../server/game/native/dungeon_party_windows_test.go)

## 地形细节与距离雾

| 级别 | 加载方式 |
| --- | --- |
| 全图概览 | `terrain.overview_scene` 提供常驻的低成本地表。用区块 ID 命名根节点的直接子节点，较细的同区块场景就绪后自动隐藏对应概览片。 |
| 区域代理 | 区块可通过 `proxy_scene` 提供只有视觉网格的简化场景。角色处在 `terrain.proxy` 范围时按需读取。 |
| 近处细节与碰撞 | `terrain.detail` 是近处可加载完整场景的范围。基于角色速度向前预取 `lookahead_ms`，同时优先准备脚下和下一步需要的碰撞。 |

`horizontal` 是平面半径，`below` 和 `above` 分别是向下和向上的距离。三者以毫米填写。`retain_ms` 让已经就绪的细节在玩家离开后多保留一段时间，降级时等代理就绪再切换。概览和区域代理都只提供视觉，下一步所需的完整场景准备好后才继续本地移动。`fog_start` 和 `fog_end` 控制从相机算起的距离雾，云桥设为 22 米和 55 米。场景在后台读取并分批入树。 [Godot 后台加载](https://docs.godotengine.org/en/4.7/tutorials/io/background_loading.html) · [Godot 距离雾](https://docs.godotengine.org/en/4.7/tutorials/3d/environment_and_post_processing.html#fog)

`terrain.chunks` 定义资源块。`terrain.areas` 可设室内场景的边界，供 Godot 选择细节和调整相机。`terrain.prefetch_links` 用三维 `trigger` 和可选 `from_area` 提前加载指定场景块。`targets` 引用 `terrain.chunks` 中的 ID。 [客户端流送](../../client/game/SpatialSceneStream.cs)

## 计算驻留

服务器使用 `simulation.regions` 的逻辑边界和对象定义。`simulation.residency.active` 和 `simulation.residency.warm` 分别控制计算和预热的范围。预热范围沿认可的移动方向延伸 `lookahead_ms`，`lead_limit` 限制最大延伸距离。`simulation.prewarm_links` 可以用 `trigger` 和可选 `from_area` 单独为洞口、井道、楼梯或传送点指定预热条件。`targets` 引用 `simulation.regions` 中的 ID。

| 状态 | 房间中的工作 |
| --- | --- |
| 激活 | 有玩家的有效计算范围覆盖可交互对象时，在房间 tick 中发布对象并处理玩法。多人需求合并，一个守卫只有一份状态。 |
| 预热 | 来自移动前方、入口连接或刚退出的活跃区，准备对象状态。守卫保持等待，不参与战斗或同步。 |
| 休眠 | 最后一个来源离开后，先等 `active_grace_ms`，然后等 `warm_grace_ms`，释放运行时状态。有变化的血量等结果继续保留在房间中。 |

`simulation.areas` 定义房间里的逻辑空间，`simulation.regions[].area` 把可计算内容归入指定空间。每个空间可以覆盖整套 `residency`，独立设置距离和宽限时间，时间根据房间 tick 频率换算。云桥在井口 X=21 米时已能预取洞窟场景，服务端从 X=21.5 米起才预热洞内守卫。有人进入洞内的计算范围后，守卫才开始参与模拟。即便有玩家离开，其他仍在洞里的玩家也可以继续维持计算。 [房间驻留实现](../../server/game/native/spatial_residency.go)

## 三维网络 AOI

平面网格按 `record_grid.cell_size` 分桶，并根据 `network_interest.horizontal` 推导要查的格子数。房间再用实际的水平圆形距离、上下高度范围与空间标识过滤候选。封闭区域以认可的 XYZ 决定归属，进入后仍留在同一个房间。开敞的桥面、地面和高台可以共享空间，楼层是否互相可见由距离条件决定。客户端沿用快照时钟对 XYZ 一起插值。 [可见性判定](../../server/game/exploration/spatial.go)

## 验收命令

```powershell
ctest --test-dir simulation/out/build/windows-vs2026 -C Release --output-on-failure
simulation/out/build/windows-vs2026/Release/astra_sim_spatial_tests.exe --benchmark

$env:ASTRA_TEST_GODOT_EXE = 'C:/public/Godot_v472/Godot_v4.7.2-stable_mono_win64_console.exe'
python -B -u server/scripts/test_postgresql.py --wsl-distro Ubuntu-24.04 --client -- ./game/native ./game/exploration -run '^(TestSpatialExpedition|TestPostgresSkyway|TestSpatialInterest|TestSpatialSceneIndex)' -v
```

Go 验收圆形视野跨格、洞窟预热、两名玩家的需求合并、激活到休眠以及检查点。另用重划地形、调整地形保留时间和移除场景预取的配置对照服务端状态，并核对改动模拟规则前后的场景目录。两个 Godot 客户端走桥上和桥下并攻击本层目标。一人飞到高台，核对营地细节降级为代理，再通过竖井验证场景先加载、进入洞内后出现守卫，最后飞回地面。全图概览、距离雾和宝库裁决也在同一验收中检查。

Windows x64 Release 的局部查询基准放入 32,769 个包围盒，对 129 个查询体积重复测量。两种方法返回的候选完全相同，八叉树平均约 0.20 微秒每次，线性扫描约 13.5 微秒每次。完整的两席场景用例走实际 Godot、GNS 和 PostgreSQL。
