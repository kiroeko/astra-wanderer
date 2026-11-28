# 宿主资源监控

运营台「宿主资源」按节点读真实进程 PID、CPU、驻留内存、UDP 连接数，以及操作系统的 CPU 与可用物理内存。`GET /v1/admin/host/resources` 默认读取当前入口进程。传 `?node={id}` 可查询同集群的在线宿主，转发后原运营凭证仍会被校验。节点目录使用 `GET /v1/admin/host/resources/nodes`。两个接口和 `GET /metrics` 都要求运营会话及 `metrics.read` 权限。[运营权限](OPERATOR_ACCESS.md) · [Colyseus Monitor 参考](https://github.com/colyseus/colyseus/blob/8ddb8531da217eb100054fd8d869cf109cbc72ce/packages/monitor/src-backend/index.ts)

## 新建房间选址

「宿主资源」下方显示每个持有租约的宿主的地区、可承载玩法、房间与连接用量、CPU、内存和租约截止时间。面板列出当前跳过该节点的原因。已有房间和保留席位沿用原宿主。集群入口可以继续服务账号并把新房转发给其他节点。

拥有 `nodes.placement` 权限的运营人员可在面板暂停或恢复某台宿主接收新房。暂停只对当前租约有效，进程重启后解除。排空中的节点继续由停机流程管理。写入和审计同 PostgreSQL 事务提交，重复设置同一个值不会新增审计记录。读取使用 `GET /v1/admin/host/placement` 和 `metrics.read`，修改使用 `PUT /v1/admin/host/placement/{node}`，请求体为 `{"paused":true}` 或 `{"paused":false}`。[权限模板](OPERATOR_ACCESS.md)

选址只考虑租约有效、支持所请求玩法、可接收新房且容量未满的宿主。负载采样随租约定期更新。匹配优先选票据地区内可用节点，接着按房间使用比例、连接使用比例、本节点和稳定节点 ID 排序。目标节点在房间公布事务中复核租约和新房准入，目录与运营台共用已登记的状态。嵌入 Go 服务时，可通过 `HostClusterOptions.SelectHost` 对合格节点重排或缩小名单，路由地址仍从目录读取。[启动设置](CONFIGURATION.md#宿主和传输) · [选址回归](../../server/platform/backend/host_placement_postgres_test.go)

双宿主回环强停测试中，两个 GNS 客户端在进程终止后约 8.2–12.5 秒收到新票并在替代房间继续操作，活跃租约期间只有原席位有效。恢复时间受终止时的租约剩余时间与下一次续期周期影响。只断开房间宿主的 PostgreSQL 路径时，现场探针收到原宿主主动关房，再观察到租约过期后重新发票。[强停验收](../../server/scripts/postgres_host_failover.py)

## 读数范围

| 读数 | 计算方法 |
| --- | --- |
| `process.cpu_seconds` | 该进程累计的用户态加内核态 CPU 时间。 |
| `process.cpu_percent` | 两次采样的进程 CPU 时间增量除以经过时间及进程可用逻辑 CPU 数。占满进程可用核心时接近 100%。 |
| `process.working_set_bytes` | 操作系统给出的驻留内存。Windows 使用进程工作集，Linux 读取 `/proc/self/statm` 的驻留页数。 |
| `system.cpu_percent` | 操作系统汇总 CPU 计数的采样差。Windows 使用 `GetSystemTimes`。在超过 64 个逻辑处理器的 Windows 主机上，该 API 可能只反映进程的主要处理器组。 |
| `system.memory` | 操作系统视角的物理内存总量和可用量。 |
| `transport_connections` | 所选进程最近一次 UDP 轮询完成后仍跟踪的连接数，包括等待入房的连接。 |

读数按所选节点返回。部署在同一台机器上的多个进程可以分别看各自的驻留内存和 CPU，同时看到同源的系统物理内存。每进程复用 500 毫秒内的采样，CPU 百分比需要两个有效样本。首次读取或系统采集失败时，缺少的字段会省略。Windows 有真实运行验收，Linux 采集器已交叉编译，其他系统可返回 PID 和传输连接数。[Windows 进程内存](https://learn.microsoft.com/en-us/windows/win32/api/psapi/nf-psapi-getprocessmemoryinfo) · [Windows 进程 CPU](https://learn.microsoft.com/en-us/windows/win32/api/processthreadsapi/nf-processthreadsapi-getprocesstimes) · [Windows 系统 CPU](https://learn.microsoft.com/en-us/windows/win32/api/processthreadsapi/nf-processthreadsapi-getsystemtimes) · [Windows 物理内存](https://learn.microsoft.com/en-us/windows/win32/api/sysinfoapi/nf-sysinfoapi-globalmemorystatusex) · [Linux procfs](https://docs.kernel.org/filesystems/proc.html)

Prometheus 使用同一数据源，CPU 比例为 `0–1`。常用指标包括 `astra_process_id`、`astra_transport_connections`、`astra_process_cpu_seconds_total`、`astra_process_cpu_utilization_ratio`、`astra_process_working_set_bytes`、`astra_host_cpu_utilization_ratio` 及 `astra_host_memory_*_bytes`。Windows 双进程测试比对实际子进程 PID、两次采样和远端抓取。原生 UDP 测试验证同时存在两个真实连接时返回的数量。[集群验收](../../server/scripts/test_postgresql.py) · [UDP 验收](../../server/game/native/backend_udp_windows_test.go)
