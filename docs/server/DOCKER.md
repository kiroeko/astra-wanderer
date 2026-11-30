# Docker Compose 部署

首版用一个 `combined` 宿主提供 HTTPS API、匹配和 GNS UDP 房间。Compose 先等 PostgreSQL 17 就绪，再运行一次 `migrate`，迁移成功后启动 Astra。`postgres_data` 卷保存数据库，`astra_state` 卷保存该宿主的待提交事件日志。Redis 可选，PostgreSQL 和 Redis 的端口仅在 Compose 网络内使用。[服务端部署与备份](BACKEND.md)

## 启动

在 x64 Linux 主机或 WSL 的仓库根目录运行。需要 Docker Engine、Compose 插件、Python 3.10 以上和 OpenSSL 3。Go、C++、CMake 和游戏依赖由 Docker 构建环境提供。

```sh
python3 server/scripts/prepare_compose.py
docker compose up -d --build --wait
docker compose ps -a
curl --cacert server/configs/compose.local/tls.crt https://localhost:17443/readyz
```

默认向本机发布 HTTPS `https://localhost:17443` 和 UDP `127.0.0.1:17000`。Windows 客户端访问运行在 NAT 模式的 WSL Docker 时，在首次配置时用 WSL 的 IPv4 生成公告地址、证书和端口映射。在 PowerShell 的仓库根目录执行以下命令。

```powershell
$astraWslAddress = ((wsl.exe -d Ubuntu-24.04 --exec hostname -I) -split '\s+')[0]
wsl.exe -d Ubuntu-24.04 --exec python3 server/scripts/prepare_compose.py --bind-ip $astraWslAddress
wsl.exe -d Ubuntu-24.04 --exec docker compose up -d --build --wait
```

此时客户端使用 `https://<WSL IPv4>:17443`，房间票据公告该地址的 UDP 17000。自签名证书可通过 `curl --cacert` 单独信任，Godot 客户端使用系统证书信任库。WSL 地址变更时，同步更新 `config.json` 的 `host.public_api` 和 `host.public_udp`、`ports.yaml` 的发布地址，并更换匹配新地址的证书。

## 配置和运维

- Astra 启动参数集中在 `server/configs/compose.local/config.json`，包含数据库、玩法和管理员设置。初始化时生成应用数据库角色与 PostgreSQL 管理角色的独立密码。数据库只在空卷初始化时读取密码文件，修改文件后也要在 PostgreSQL 内轮换对应角色密码。初始化脚本保留已有配置和证书。该目录及凭据由 Git 忽略，Docker 通过只读文件挂载提供给需要它们的服务。[启动 JSON 指南](CONFIGURATION.md)
- 修改启动配置后，执行 `docker compose up -d --wait --no-deps --force-recreate astra`。设置 `administrators` 后，可用 `docker compose run --rm --no-deps astra provision-admin -config /run/secrets/astra_config` 创建管理员。[运营台部署](../admin/README.md)
- 如需 Redis，先运行 `docker compose --profile redis up -d redis`，再在 JSON 中设 `redis.url` 为 `redis://redis:6379/0` 并重建 Astra 容器。[Redis 配置](CONFIGURATION.md#redis-跨宿主通知)
- `docker compose logs migrate astra` 用于检查迁移和开服。用 `docker compose stop` 停服时，Astra 会先排空房间。调整 `host.drain` 时也要确认 Compose 的 `stop_grace_period` 有足够时间完成停机。正常停止或 `docker compose down` 保留命名卷，`down -v` 会删除项目的数据卷。
- 本地配置使用自签名 HTTPS 和 GNS 直连方式，适用于可信网络。公网部署使用可信 HTTPS 证书和 GNS 双向认证，通过 `ports.yaml` 发布实际端口，同时将客户端可达的 HTTPS 和 UDP 端点写入 JSON。[公网认证与多宿主配置](CONFIGURATION.md)

## 镜像和 CPU 架构

[Dockerfile](../../server/Dockerfile) 的构建和运行阶段使用 Ubuntu 24.04。镜像随附运行库，宿主可以是其他支持 Docker 的 x64 Linux 发行版。当前通过验收的平台是 `linux/amd64`。Go 开服程序以及 C++、GNS、模拟的 `libastra_native.so` 在同一目标架构下构建并随镜像一起发布。

支持 Linux ARM64 时，扩展现有的 Go、CGO 和 C++ Linux 构建，并在原生 ARM64 环境验证加载共享库、启动、入房和模拟。验收后仍使用同一个 Dockerfile，通过 Buildx 为 `linux/amd64` 和 `linux/arm64` 分别构建，将两份产物放到同一个镜像标签下。Compose 引用该标签时 Docker 会自动选择与宿主匹配的版本。[Docker 多平台构建](https://docs.docker.com/build/building/multi-platform/)

## 容器验收

在 x64 Windows 的 Ubuntu 24.04 WSL Docker 上，从空卷验证了初始化、迁移与 HTTPS 就绪。两个 Windows SDK 客户端通过映射的 UDP 端口进入同一个 C++ 演练房间，收到模拟状态并恢复原席。排空后删除并重建容器，原账号、角色、农场种植记录和宿主日志卷保留，启用 Redis 的宿主也通过就绪检查。用错误的启动配置让迁移退出失败后，游戏宿主保持未启动。
