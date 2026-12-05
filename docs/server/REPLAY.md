# 对局录制与回放

每份房间录制都保存初始状态、房间设置、规则标识、逐 tick 输入和输出摘要。`RoomOptions.Ruleset` 记录生成这场对局的玩法规则版本。它独立于网络协议 v1。例如 `farm/v1` 标识一套具体的农场规则。

权威房间在每次步进前记录 `WallTimeMS`。探索回放使用当时的时间样本判断食物 Buff 的绝对期限。检查点持久化同一个到期时间，宿主恢复后使用新一拍的采样时间。技能的房间内 Buff 继续按模拟 tick 计算。[食物与战斗效果](GAMEPLAY_DESIGN.md#食物与战斗效果)

新建的个人探索房在房间目录准备完成后加载未到期的守卫冷却，将剩余 tick 记到第一步的 `InitialWorldData`。回放从这份输入启动，检查点续跑则从镜像恢复计时。房间首步的持久状态读取和内容配置指纹各有自己的生命周期。[普通怪刷新](GAMEPLAY_DESIGN.md#普通怪刷新)

离线重放负责诊断单房，对局检查点负责受支持房间的故障接管。整世界回滚属于范围外项目。[联机实现范围](ARCHITECTURE.md#联机实现范围)

在正式服务的启动 JSON 中设置 `"host": {"record_directory": "../out/replays"}` 后，新建房间会各自产生一份以房间和 epoch 命名的 JSONL 文件，可凭文件定位具体对局。目录相对于配置文件。默认关闭录制，启用后每房使用 64 步后台队列。磁盘持续跟不上时，该房停止录制，房间继续模拟。可用前缀校验读取最后一个完整 tick，运营指标 `recording_failed` 标记异常。目录占用随录制时长增长，由部署方设置归档和保留时间。玩家存档与资产走 PostgreSQL。

在仓库根目录运行以下命令。文件路径相对于 `server`，可以按指定顺序查看权威输出。默认校验整份录制。异常中止的文件加 `-allow-prefix`，工具会报告最后一个已验证的 tick。原生战斗需要对应规则的 DLL，可用 `-dll` 指定路径。

```powershell
go -C server run ./cmd/astra replay -file ./out/replays/room.jsonl
go -C server run ./cmd/astra replay -file ./out/replays/room.jsonl -ticks 8,0,3
```

## 版本与校验

录制要求提供 1 至 128 字节的规则标识。当前 `ReplayRulesets` 注册了演练 `arena/v1`、探索 `expedition/v1` 和共耕农场 `farm/v1`。工具根据文件头选择对应的 `WorldFactory`。缺失标识或当前没有注册该玩法时，验证立即失败。回放与网络协议当前均为 v1。

规则声明同时供启动配置、实时建房和回放使用。启动时检查动作、信号和状态契约，房间按规则声明构造。探索宿主使用启动时编译的地图，回放用录制里的地图初始化同一套探索规则。新增同规则的地图只需配置地图，新增规则时在目录注册一次。[规则声明](../../server/game/catalog/rulesets.go)

演练和探索的摘要包含角色公开的 Buff 状态。探索使用录制内的地图数据恢复九宫格 AOI，击倒事件的公开坐标与仅供服务端使用的贡献者数据和遭遇等级分别计入摘要。世界档位的初始值、后续修订和每拍连接状态都来自录制输入，检查点保留交战守卫已锁定的强度。[回放命令验收](../../server/cmd/astra/replay_test.go)

`rules.Verify(reader, observer, false)` 从初始状态模拟每个 tick，检查输出摘要和终止记录。`allowPrefix=true` 可读取异常中断的录制，并报告最后验证的 tick。两种读取方式都会报告完整行中的内容错误。摘要分歧返回 `ReplayDivergence`，包括 tick、预期摘要和实际摘要。

房间启用录制且使用动作前置钩子时，额外记录通过基础校验的原始载荷、拒绝或通过的决策，以及该 tick 的核对摘要。通过钩子的动作以最终载荷进入 `TickInput.Commands`，拒绝的动作不进入模拟。回放校验两者的对应关系，用已记录的最终命令重演权威输出，回调的外部观察不会被再次触发。 [动作钩子](../network/PROTOCOL.md#动作钩子)

## 定位某一个 tick

框架的回放、前缀校验和随机读取位于 [platform/core/netcode](../../server/platform/core/netcode/)。[正式命令](../../server/cmd/astra/replay.go) 注册项目的玩法工厂。查看现成的对局输出时，`BuildReplayViews` 可针对任何已注册的玩法验证整个录制，将逐 tick 的权威投影放入临时文件。随后使用 `FrameAt(tick)` 随机读取。调用方在使用后关闭缓存。

带区域索引的世界在 tick 0 记录完整区域种子及网格参数，后续 `Frame.RegionChanges` 保留当步的增量。要重建某时刻的整张对象表，需从种子依次应用变更，或从带索引的玩法检查点恢复。房间运行时，`Room.HistoricalRegion` 可以在回溯窗口内直接查询单条记录当时的值、所属空间和坐标。

定向房间事件的规范化收件范围、载荷与原始顺序也参与帧摘要。录像逐帧导出供受信人员使用，可包含仅发给单个玩家的载荷。客户端通过当前房间的收件人和可见性规则接收事件。[房间事件收件人](../network/PROTOCOL.md#房间事件收件人)

需要从某个 tick 起继续运行规则时，玩法可以实现 `ReplayCheckpointWorld` 的两个方法，保存和恢复决定下一次 `Step` 的全部内部状态。共耕农场保存成员和作物文档。框架同时保存该 tick 的权威投影、回溯历史窗口和下条输入的文件偏移。

```go
rules := netcode.ReplayRulesets{farm.ReplayRuleset: farm.NewWorld}
index, err := netcode.BuildReplayIndex(file, fileSize, rules, 300)
if err != nil {
    return err
}
return index.ReadRange(960, 990, renderFrame)
```

构建索引时会校验整场。示例在内存中每 300 tick 保存一个检查点，读取时从 tick 900 的检查点重演，向调用方返回 960 至 990 的帧。可以对同一个索引重复或并发读取。调用方保持源文件打开且内容稳定，单次读取会校验检查点之后每一步的输出。缩短检查点间隔可减少跳转后的计算量，内存占用随检查点数量及保存的世界大小增长。常规 TickInput 和历史查询在这些路径中保持相同语义。

原生演练 `arena/v1` 已接入此索引。检查点保存 C++ 战斗 tick、席位和 NPC、在途命中目标及冷却、属性与 Buff 实例、行为树节点和黑板。Go 同时保存回合计时、动作代次和席位配置。Windows 和 Linux 宿主都从原生库校验并恢复同一份检查点格式，再继续 `Step`。恢复时核对 SHA-256，并拒绝损坏、频率不匹配或席位不一致的数据。探索的逐 tick 回放依然可用。[原生检查点续跑回归](../../server/game/native/arena_checkpoint_test.go)

## 权威房间检查点

实现完整私有状态恢复的房间可以用 `RoomOptions.Recovery` 启用 `Room.Checkpoint`。采集在房间完成一步后运行，限 2 MiB，持久化由上层协调。恢复核对房间 ID、规则、初始数据、运行配置和状态 Schema 指纹。已入场席位通过原重连凭据恢复，检查点只保存其摘要。房间 tick、角色 ID、动作回执、移动及已消费输入序号和回溯历史保留。重连后发新的权威基线，尚在传输中的指令按原重连流程处理。未使用的入场票据需要重新申请。

对象图和其他玩法记录可以进入房间检查点。历史保存最早一帧的全局和区域记录种子，后续每步只保存变化。区块观察者、休眠宽限和下一步唤醒或休眠请求也一起保存。玩法的 `SaveReplayState` 管理权威状态和排队未发布的更新，恢复后的 `InitialFrame` 返回保存 tick 的完整已发布视图。房间核对这个视图和历史重建的结果，再为原席按当前 AOI、归属和权限建立基线。已消费的 `OfferWorldState` 修订也会随检查点保存，恢复后只接收更高修订。[对象图检查点测试](../../server/platform/core/netcode/room_checkpoint_graph_test.go)

恢复后可另起一份同 epoch 的录制，从原检查点的 tick 开始验证，继续使用 v1。录制起始块保存私有模拟和历史数据以及摘要。房间席位标识、租约和重连凭据留在接管检查点内。录制文件供可信服务端诊断，可能包含只有特定席位可见的状态。索引、逐步验证和逐帧读取均以各录制的起始 tick 为准。房间插件和信号队列仍需独立的检查点支持。[房间快照测试](../../server/platform/core/netcode/room_checkpoint_test.go)

Windows 回归采集一场拥有两名玩家和活跃 Buff 的原生战斗，关停旧 UDP 端点，再以同一房间 ID 切到新 GNS 端点。两名玩家用各自原凭据重新进入，原角色 ID、Buff 到期 tick 和动作回执得到保留。该场景由测试显式协调两个端点。[原生 GNS 回归](../../server/game/native/room_checkpoint_gns_windows_test.go)

### PostgreSQL 权威转移

启用了完整检查点的顶层房间可以保存最近一份已验证状态。储存要求当期宿主租约、单调 tick 和完整席位匹配。保存后最多保留 45 秒，期间过期宿主的目录和角色席位不会被其他建房或发票请求占用。检查点记录采集时的玩法发布指纹。在同一有效期内转交暂存检查点时保留原指纹。匹配的宿主才会将检查点纳入扫描，并在声明接管与公布地址时复核同一指纹。接管事务检查源和目标的启动代次、目标容量、原房间归属、检查点摘要以及现存账号和登录会话。此阶段保留房间 ID 和席位，列表与查房接口继续隐藏房间。

目标先重建权威状态，再用原接管凭证发布新地址和 UDP 身份。发布必须匹配构建房间时实际使用的检查点内容，并再次检查账号和登录准入。在目标 UDP 注册完成之前，抢先发来的重连请求可以重试。若目标在准备时失效，下一宿主可以从仍有效的同一检查点接手。若座位、账号或绑定登录有变化，此轮拒绝恢复整房。到期后按普通租约规则回收。旧宿主 ID 在其保留记录转出或到期后可再次启动。[PostgreSQL 竞争与权限回归](../../server/platform/backend/room_recovery_store_postgres_test.go)

演练击倒产生的结果和该 tick 的私有检查点使用一个 PostgreSQL 事务。事务提交前，房间尚未发送这一步的状态或动作回执。检查点包含该步已裁决的动作，宿主迁移依据原逻辑 epoch 继续。若数据库已有更新的战斗结果，较早镜像不能接管。测试验证劫持旧镜像会失败，并通过约束故障确认奖励事务失败时原检查点保持有效。[结果提交与恢复事务验收](../../server/platform/backend/room_recovery_store_postgres_test.go)

启用演练恢复的宿主每两秒采集最多 32 间已有角色入场的演练，按 ID 轮转，另有维护任务每轮尝试最多八间待接管房。普通采集在内存完成，PostgreSQL 由维护任务写入。已经开放过的房间仅能从最近一次源租约续期前五秒以内或之后的检查点接管。目标有两秒完成已领取的准备事务。若其超时，仍有效的镜像可由同一宿主或另一宿主重新领取。托管进程失效时，玩家进入已恢复房间需要重新发现目标地址。[启动配置](CONFIGURATION.md) · [Windows 跨进程 GNS 回归](../../server/platform/backend/room_recovery_process_windows_test.go)

检查点保存每席的保留策略。采集前已断开的席位保留原 UTC 截止时间，接管停顿和已经接受但尚未收到房间基线的连接都不会续期。采集时仍在线的席位从新宿主开放恢复时使用本席的保留时限，以检查点保留期为上限。手动释放会同时删除持久席位并推进可接管检查点的最早 tick。同一角色重新入场后，早期镜像也无法恢复旧凭据。更新到包含其余席位的检查点后，其他席位可继续通过原凭据恢复。[重连预算回归](../../server/platform/core/netcode/reconnect_retention_test.go) · [持久释放回归](../../server/platform/backend/seat_reconnect_postgres_test.go)

恢复的模拟等第一个原席位通过验证，然后最多再等两秒，让检查点时在线的原席位能一起从保存 tick 的下一步继续。等候受席位和镜像原有效期约束。超出这一窗口返回的玩家取得届时的权威状态。[恢复等待回归](../../server/platform/core/netcode/room_checkpoint_test.go)

两个实际 `astra.exe` 宿主使用 C++ 演练、原生 GNS 和 PostgreSQL 运行强停验收。两名独立 C# 客户端通过账号会话定位新宿主，用签名 GNS 自动恢复。故意将两名玩家的拨号错开一秒，两人仍从保存 tick 的下一步继续。房间 epoch、原席位、受伤 NPC、Buff 到期 tick 和待确认动作回执均保留，两名角色各获得一次奖励。最近三次同类验收耗时约 14 至 16 秒。生产启动配置默认关闭该能力。[签名 GNS 双客户端强停验收](../../server/game/native/managed_authority_failover_windows_test.go) · [底层 GNS 回归](../../server/game/native/authority_failover_windows_test.go)

## 跨宿主接管设计

生产支持顶层原生演练和启用了检查点的顶层个人远征。恢复的房间保留原房间 ID、逻辑 epoch、角色 ID 和重连凭据。宿主标识与启动代次标识具体进程，PostgreSQL 确认当前唯一写入者。连接地址按当前宿主分配，客户端重查地址后直接连接。这与 Nakama 的权威对局归属及 GameLift 的连接指派分别对应。[原地续跑和安全重进](PLAYER_WORLDS.md#断线与宿主更替) · [Nakama 权威对局](https://heroiclabs.com/docs/nakama/concepts/multiplayer/authoritative/) · [GameLift 会话分配](https://docs.aws.amazon.com/gameliftservers/latest/developerguide/gamelift-howitworks.html)

### 林地私有镜像和世界修订

林地检查点保留 C++ 活动和休眠守卫、位置和血量、行为树、攻击前摇及 Buff。Go 保存已驻留的碰撞块和租期、传送口、机关已提交视图与排队变更、飞行中的投射物及其发布锚点。恢复时先按地图重建碰撞工作集，再验证和接续原生模拟。C++ 流送部分最多 1 MiB，完整房间镜像继续使用 2 MiB 上限。地图或 Schema 变动由发布指纹检查捕获。[原生镜像](../../simulation/src/arena.cpp) · [远征镜像](../../server/game/native/expedition_checkpoint.go)

检查点以一个房间的权威为单位。有占用的子地图和未完成的过图会影响整个世界房间族。顶层续跑须先确认这些交接已没有待处置的席位。否则沿用世界的安全重进，让原世界在一处重新建立，确保访客的有效成员权和过图收据一致。[个人世界房间族](PLAYER_WORLDS.md#断线与宿主更替) · [接管范围校验](../../server/platform/services/rooms/directory/authority.go)

启用续跑的个人远征先把战果交给宿主日志，再继续模拟。存在待投递战果时暂停采集新的权威检查点。后台向 PostgreSQL 提交掉落及持久战果时，同步抬高检查点最低 tick。机关或关键遭遇会变更世界修订，后续稳定帧在看到该修订后重新建立可恢复的镜像。宿主在这个间隙失效时，已提交的奖励随个人世界安全重进，尚未提交的战果可由检查点中的战斗重新产生。后台对拒绝的关键击倒投递绑定房间权威和原击倒 tick 的确定性复位，日志在房间确认后才完成。这个信号的重试由日志保证，恢复检查点包含已执行信号产生的状态。[战斗结果](../../server/game/expedition_settlement.go) · [战果权限与检查点围栏](../../server/platform/backend/personal_world_recovery.go)

关键首领完成收据以世界、地图和遭遇为唯一键，决定这场遭遇是否已结算。存档的 `completed_encounters` 供后续房间初始化时识别已完成遭遇。完成收据、存档投影、奖励掉落和有序投递回执在同一 PostgreSQL 事务中提交。重投时发现收据和投影不一致，结算事务会失败，日志保留待处理结果。[关键遭遇写入](../../server/game/expedition_encounters.go) · [结果重投校验](../../server/game/expedition_settlement.go)

- **保留权威记录。** 有新鲜检查点的房间保留目录和角色席位，直到保留期满或新宿主完成接管。明确关闭的房间走正常关闭流程。超过期限后恢复常规分房和席位回收。
- **分阶段交接。** 新宿主重建规则和状态后，以事务确认源宿主已失去写权限、目标租约仍有效、当前账号和席位准入仍有效，并迁移目录归属。提交发布事务后，定位接口返回已启动的目标 GNS 端点。若请求在房间完成本地注册前到达，目标返回可重试的 `OVERLOADED`，客户端重新拨号。源宿主租约过期、目标恢复中失去租约和多个宿主竞争时都按代次校验。异常终止后从最后一个可验证的持久边界恢复。
- **保持序号和结果一致。** 较早的检查点可以回退动作和输入确认号。C# 客户端在保留窗口内按原序号补发，已向调用者完成的动作回执在重放时去重。持久结果、检查点和当前宿主代次一起提交，奖励结果编号沿用逻辑房间、epoch 和 tick。[C# 补发测试](../../server/game/native/managed_checkpoint_windows_test.go)
- **按登录和宿主认证。** 通过现有账号会话访问控制面，收到同一逻辑房间的新地址和 UDP 宿主身份，随后带原重连凭据拨号。目标宿主校验席位与已撤销登录。客户端保留当前会话中的未完成操作，按照恢复基线重新对齐。对于错代、已关闭或到期房间，客户端结束本次恢复。

原生演练的计划内迁移还需单独设计停止分配、主动通知重连与最终检查点。多房压测需记录检查点 CPU、大小、持久化延迟和回退 tick 分布。
