# Astra Wanderer 后端

Go 服务端负责账号、房间和持久化。Godot 通过 HTTPS 完成登录和进房准备，再通过 GNS UDP 连接房间宿主。每个房间有独立的权威 tick，C++ simulation 接受经过验证的数据并返回本次模拟结果。MySQL 保存跨重启的数据。

React 运营台是独立的 `admin/` 项目，通过 Go 提供的管理 HTTP API 工作。后端校验每项管理权限，记录操作者、目标、结果和时间。前台接口和运营接口使用各自的授权范围。

## 数据与生命周期

- `AccountID` 持久标识登录身份。`CharacterID` 持久标识角色实例。`ActorID` 在一个房间 `epoch` 内标识模拟实体。
- 房间目录记录玩法、可见性、容量、状态和宿主公开地址。每个房间实例只有一个宿主可以写入运行状态。
- 有效座位数包含连接中、重连保留和进房预留。预留由房间串行处理。整队预留要么全部成功，要么原有状态保持一致。UDP 连接使用一次性入房票据。掉线使用房间内重连令牌。主动离房立即释放席位。
- 房间在内存里每 tick 运算。角色初值在进房前从 MySQL 读取。持久化在 tick 之外执行。角色存档校验版本，重要经济操作按唯一业务 ID 在事务里提交。战斗录制按相同规则验证整局过程，角色存档按业务定义恢复。
- 玩法注册决定规则工厂、显示状态和存档需求。地图内按玩家视野选择实体，房间之间的传送由房间服务协调。

## 验收清单

- [x] MySQL 账号、会话刷新与登出、角色列表和版本化存档的存储层
- [x] 账号、会话和角色 HTTP API
- [x] 房间列表、创建、加入、关闭、整队席位预留、主动离开和断线恢复
- [x] Godot 账号大厅、登录选角、创建或加入同一 UDP 房间、掉线重连和主动离开
- [x] Godot 组队、队伍匹配和整队入房
- [x] 队伍邀请和在线状态、单人及队伍排队与取消
- [x] 背包、交易、权威战斗奖励、重启恢复和重复请求测试
- [x] 好友、屏蔽、聊天和可重试通知
- [x] 排行榜、赛季和分页查询
- [x] React 运营台构建及代理联调、管理权限、审计、健康检查、指标和停服排空
- [ ] 玩法注册、按玩家裁剪状态、房间宿主路由及容量测试

## MySQL 测试

在仓库根目录运行 `python ./server/scripts/test_mysql.py`。脚本使用本机 MySQL 程序，在临时目录和动态回环端口启动独立数据库。构建原生库后，该命令也会覆盖 HTTP 登录、两人真实 UDP 入房、战斗指令、席位重连和主动离开。用 `python ./server/scripts/test_mysql.py --client` 同时验证 Godot 使用的 C# HTTP 和 UDP 客户端库。

## 运行持久化后端

创建专用 MySQL 8 数据库，用环境变量 `ASTRA_MYSQL_DSN` 提供连接串。先用有迁移权限的账号初始化，再用可读写游戏表的账号启动服务。以下命令在 `server` 目录执行。

```powershell
go run ./cmd/astra migrate
go run ./cmd/astra serve
```

默认 HTTP 为 `127.0.0.1:7080`，UDP 为 `127.0.0.1:7000`。公网 HTTP 由受信任的反向代理或 `-tls-cert` 与 `-tls-key` 提供 HTTPS。`-public-api` 和 `-public-udp` 用于声明客户端实际访问的地址。`-direct-ip` 用于受信任的局域网。正式 UDP 部署需要与客户端采用同一对端认证配置。

HTTP 使用 `/v1`。客户端注册 `POST /v1/accounts`，用 `POST /v1/sessions` 登录，再以 `Authorization: Bearer <access_token>` 调用角色和房间接口。用 `GET /v1/templates` 查询可用角色模板，用 `POST /v1/characters` 创建并用 `GET /v1/characters` 选角色。`GET /v1/rooms` 列出房间，`POST /v1/rooms` 新建房间。`POST /v1/rooms/{room}/reservations` 接受 `character_id`，返回 UDP 地址、房间 ID 和 Base64URL 票据。UDP `Join.ticket` 使用解码后的原始字节。主动离房通过 `DELETE /v1/rooms/{room}/members/{character}`，断线则沿用 UDP 重连凭证。HTTP 可用性检查使用 `/healthz` 和 `/readyz`。持久化格式见 [数据协议](DATA.md)。

队伍和邀请保存在 MySQL。客户端用 `POST /v1/presence` 续期在线状态，未续期的会话在 45 秒后离线。队长可通过 `POST /v1/matchmaking` 提交已选角色、在线且准备好的整队。给出 `room_id` 时整队预留指定房间，留空时按玩法等候玩家或其他队伍。队员各自通过 `GET /v1/matchmaking/current` 取自己的票据。排队阶段可取消，匹配成功后按普通房间规则离开。

演武场根据 C++ 权威击倒事件发放金币和徽章。房间 ID、`epoch` 与结算 tick 组成结果 ID。一次事务写入收据并更新所有获奖角色的余额和道具。客户端通过角色的 `/inventory`、`/rewards` 查看已确认的结果。交易使用角色的 `/trades` 发起报价，目标角色所属账号可接受，发起者可取消。报价请求需要 `Idempotency-Key`。接受交易在同一事务里转移道具和金币。

好友、申请和屏蔽使用 `/v1/social`。聊天按私聊、队伍、房间和全局频道授权。消息通过 `Idempotency-Key` 去重，列表通过 `after` 续读。通知与触发它的写入共用事务，由收件人读取并确认。赛季和总榜使用 `/v1/leaderboards/{mode}`。每个角色的名次按胜场降序和角色 ID 排序，翻页使用 `next_cursor`。

## 运营

从独立的 React 运营台登录，查看房间席位、tick 耗时和输入丢弃情况。版主可以管理账号封禁、踢出席位和移除聊天消息。运营可以管理房间准入、创建赛季、查看审计和排空节点。管理员还可以修改权限。使用管理员或运营账号的有效运营访问令牌可以访问 Prometheus 文本指标 `GET /metrics`。使用 `POST /v1/admin/node/drain` 停止该节点创建房间和接受新席位。停止进程时，`-drain` 给现有房间留出收尾时间，退出前重试已排队的奖励。部署说明见 [运营台 README](../admin/README.md)。
