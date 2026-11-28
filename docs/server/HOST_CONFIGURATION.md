# 宿主生效配置

运营台「宿主配置」可独立选择一个在线节点。页面读取该节点当前使用的启动参数，包括实际绑定端口、公告地址、HTTP 超时、网络预算、每种玩法的频率和回溯上限。资料来自启动后的宿主和模式注册，启动文件改动后需等节点重启才会出现在报告中。集群运行参数和业务灰度配置仍在「运营配置」查看。[启动配置](CONFIGURATION.md) · [Nakama 配置查看对照](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_config.go#L33)

`node.role` 给出组合、匹配或房间节点的实际职责。只有承载房间的节点发布 `udp_bind` 与 `network`。匹配节点的模式表来自供配对使用的玩法目录。`modes[].matchmaking_wait_stages` 列出自定义阶段，省略时使用平台默认等待规则。选址页面只列可承载房间的节点。[角色配置](CONFIGURATION.md#宿主和传输) · [等待阶段](MATCHMAKING.md#等待阶段)

模式报告包含可靠记录的启动间隔 `record_interval_ticks` 和等效频率 `record_hz`，以及可丢弃字段的 `record_projection_interval_ticks` 和 `record_projection_hz`。可靠记录频率为 `0` 时，运营台显示「手动」。字段间隔设为 `0` 时，运营台显示「随记录」。实际发送需要玩法 Schema 声明相应字段。单间房通过可信 Go 接口调整的节奏由该房自身维护。[房间配置](CONFIGURATION.md#房间频率和容量)

| HTTP | 返回内容 |
| --- | --- |
| `GET /v1/admin/host/config` | 入口节点的配置。来源为 `file`、`defaults` 或 `embedded`。 |
| `GET /v1/admin/host/config?node={id}` | 指定在线节点的配置。入口根据租约转发，目标宿主以原运营凭证重新授权。 |
| `GET /v1/admin/host/config/nodes` | 能选择的节点及其地址。 |

三个入口都要求运营会话和 `hosts.config` 权限。权限可从模板撤销，默认最低角色为运营。其他运营页面的读取权限可以独立配置。远端租约过期或节点不可用时返回 503。

报告包括注册供应器的名称、服务启用状态、角色模板键和存档索引名。PostgreSQL 连接池报告 `database_max_connections`、`database_max_idle_connections`、`database_max_idle_time` 和 `database_max_lifetime`。凭据、连接串、数据库名、本机路径、角色模板数据和业务配置内容都留在各自的受控入口。平台的 `HostStartupConfig` 通过显式字段接收监听信息，嵌入式宿主省略它时仍可查看从平台运行对象取得的限制和模式。[连接池预算](CONFIGURATION.md#postgresql-连接池预算)

`features.cpu_profiling` 表示该进程启用了 Go CPU 采样。采样和下载使用独立的管理员权限。[CPU 采样](HOST_RESOURCES.md#go-cpu-采样)

跨宿主集成测试启动两个配置不同的真实进程，从同一 API 读取各自的端口与房间数，并校验私有启动值不会出现在响应中。权限回归另覆盖只授予配置查看、旧会话撤权和过期租约。[双进程核验](../../server/scripts/test_postgresql.py) · [权限回归](../../server/platform/backend/host_config_postgres_test.go)
