# Docker Compose 部署

首版用一个 `combined` 宿主提供 HTTPS API、匹配和 GNS UDP 房间。Compose 等 PostgreSQL 17 就绪后启动 Astra，Astra 首次连接空库时建立当前 v1 表结构。`postgres_data` 卷保存数据库，`astra_state` 卷保存该宿主的待提交事件日志。Redis 可选，PostgreSQL 和 Redis 的端口仅在 Compose 网络内使用。[服务端部署与备份](BACKEND.md)

## 生成部署压缩包

在本机的 Git 工作区运行。脚本读取指定提交，默认使用 `HEAD`。提交更新后再打包，文件名会带上该提交编号。输出目录默认是 `server/out/deploy`，也可用 `--output-dir` 指定。包含运营台的包用提交中的依赖锁文件重建网页，需要 Node.js 22.12 以上版本和 npm，以及支持 tarfile 解包过滤器的 Python。服务端包在目标 Ubuntu 上用 Compose 构建。[打包脚本](../../server/scripts/package_deploy.py)

```sh
python server/scripts/package_deploy.py
python server/scripts/package_deploy.py --package full --arch arm64
python server/scripts/package_deploy.py --ref HEAD --package server --package admin --arch amd64 --arch arm64 --output-dir releases
```

| `--package` | 归档内容 |
| --- | --- |
| `full`（默认） | 所选架构的 Ubuntu 服务端 Compose 构建文件、部署文档和编好的 `admin/dist` |
| `server` | 所选架构的 Ubuntu 服务端 Compose 构建文件和部署文档 |
| `admin` | 可单独更新的运营台 `admin/dist` |

可以重复指定 `--package` 和 `--arch`。服务端架构默认为 `amd64`。指定 `--arch arm64` 时可以在 x64 开发机直接生成候选源码包，包内的 Compose 会指定游戏宿主使用 `linux/arm64` 镜像。把包交给 Ubuntu ARM64 服务器原生构建并验收。运营台静态文件对 CPU 架构通用，一个命令中的所有相关包共用同一次网页构建。

部署地址和凭据由目标服务器在部署时填写。脚本从 Git 读取部署所需的文件，并排除本机配置、证书、数据库卷和旧构建产物。

## 启动

在 Linux amd64 或 arm64 主机的仓库或部署目录运行。需要 Docker Engine、Compose 插件、Python 3.10 以上和 OpenSSL 3。Go、C++、CMake 和游戏依赖由 Docker 构建环境提供。

```sh
python3 server/scripts/prepare_compose.py
docker compose up -d --build --wait
docker compose ps -a
curl --cacert server/configs/compose.local/tls.crt https://localhost:17443/readyz
```

初次生成的启动 JSON 继承首发玩法白名单，包含林地主地图、石室和林地试炼。直接运行的测试服可复制开发示例后自行选择开放模式。已有 Compose 配置在升级时按实际开放的玩法核对 `gameplay.enabled_modes`。[首发模式配置](../../server/configs/config.launch.json) · [启动 JSON 指南](CONFIGURATION.md#玩法与角色)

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
- `docker compose logs astra` 用于检查建表和开服。用 `docker compose stop` 停服时，Astra 会先排空房间。调整 `host.drain` 时也要确认 Compose 的 `stop_grace_period` 有足够时间完成停机。正常停止或 `docker compose down` 保留命名卷，`down -v` 会删除项目的数据卷。
- 本地配置使用自签名 HTTPS 和 GNS 直连方式，适用于可信网络。公网部署使用可信 HTTPS 证书和 GNS 双向认证，通过 `ports.yaml` 发布实际端口，同时将客户端可达的 HTTPS 和 UDP 端点写入 JSON。[公网认证与多宿主配置](CONFIGURATION.md)

## 公网单机部署与运营台

以下步骤以 Ubuntu 24.04、同机 Caddy 和一台 `combined` 宿主为例。选择与服务器 CPU 对应的部署包。将下文中的 `203.0.113.10` 换成服务器的公网 IPv4。只有 IP 时，游戏和运营台共用一个 HTTPS 入口。有域名时，可以为两者分配各自的域名。安装 Docker Engine、Buildx、Compose 插件、Python 3、OpenSSL 和 Caddy，并在云安全组和宿主防火墙放行 `80/tcp`、`443/tcp` 和 `17000/udp`。[Docker 在 Ubuntu 上的安装](https://docs.docker.com/engine/install/ubuntu/) · [Caddy 安装](https://caddyserver.com/docs/install#debian-ubuntu-raspbian)

| 用途 | 只有 IP | 使用域名 | 流向 |
| --- | --- | --- | --- |
| 游戏 API | `https://203.0.113.10` | `https://game.example.com` | Caddy → 宿主机 `127.0.0.1:17443` → Astra `7443/tcp` |
| 运营台 | `https://203.0.113.10` | `https://ops.example.com` | Caddy 提供 `admin/dist`，同源 `/v1` → Astra |
| GNS | `203.0.113.10:17000/udp` | `203.0.113.10:17000/udp` | Docker 直接映射到 Astra 的 `7000/udp` |

### 构建服务端和启用公网 UDP

把整套部署包或包含 Dockerfile 和 Compose 的同一提交解压到服务器的固定部署目录。从部署目录执行以下命令，生成本机配置、构建镜像并签发该宿主使用的 GNS 密钥。密钥文件权限允许容器中的应用组读取，本机配置目录仍由部署账号保护。

```sh
python3 server/scripts/prepare_compose.py
docker compose build astra
docker compose run --rm --no-deps --user "$(id -u):$(id -g)" \
  -v "$PWD/server/configs/compose.local:/keys" \
  astra udp-keygen -out /keys/udp-ca.pem
sudo chgrp 10001 server/configs/compose.local/udp-ca.pem
chmod 0640 server/configs/compose.local/udp-ca.pem
```

在 `server/configs/compose.local/ports.yaml` 中设置宿主机端口。对外 HTTPS 由 Caddy 接收，因此 Astra 的 HTTPS 端口发布在宿主回环地址。

```yaml
services:
  astra-ports:
    ports:
      - "127.0.0.1:17443:7443/tcp"
      - "0.0.0.0:17000:7000/udp"
```

在同目录的 `config.json` 中更新 `host` 里的以下四项，并保留由脚本生成的其余字段。使用域名时，将 `public_api` 改成 `https://game.example.com` 对应的实际游戏域名。公告地址用于发放票据，UDP 使用玩家实际可达的公网 IP 和映射端口。HTTPS 和 GNS 分别使用各自的证书或密钥。

```json
{
  "public_api": "https://203.0.113.10",
  "public_udp": "203.0.113.10:17000",
  "direct_ip": false,
  "udp_ca": "/run/secrets/astra_udp_ca"
}
```

在 `server/configs/compose.local/compose.public.yaml` 保存以下覆盖配置，使 Astra 可以读取 GNS 签发密钥。

```yaml
services:
  astra:
    secrets:
      - astra_udp_ca

secrets:
  astra_udp_ca:
    file: ./server/configs/compose.local/udp-ca.pem
```

在 `config.json` 顶层填写 `administrators`，每项填写 `username`、`display_name` 和至少 12 字节的随机密码，邮箱选填。启动后执行管理员初始化。[初始管理员配置](CONFIGURATION.md#初始管理员)

```sh
docker compose -f compose.yaml -f server/configs/compose.local/compose.public.yaml \
  up -d --wait
docker compose -f compose.yaml -f server/configs/compose.local/compose.public.yaml \
  run --rm --no-deps astra provision-admin -config /run/secrets/astra_config
```

初始化成功后，可清空 JSON 里的 `administrators`。管理员账号和密码哈希已保存在 PostgreSQL。

### 发布运营台和 HTTPS 入口

部署包可以直接提供 `admin/dist`。从源码构建时，使用 Node.js 22.12 以上版本执行 `npm --prefix admin ci` 和 `npm --prefix admin run build`。同源部署使用默认的相对 API 地址，浏览器通过运营台所在的 HTTPS 入口访问 `/v1`。Caddy 要代理整个 `/v1`，运营令牌刷新使用 `/v1/sessions/refresh`。

```sh
sudo install -d -m 0755 /var/www/astra-admin
sudo cp -a admin/dist/. /var/www/astra-admin/
sudo install -m 0644 server/configs/compose.local/tls.crt /etc/caddy/astra-upstream.crt
```

在 `/etc/caddy/Caddyfile` 中加入共用的反向代理配置。Caddy 通过回环地址访问 Astra，并校验由初始化脚本生成的上游证书。[上游 TLS 配置](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy#the-http-transport)

```caddyfile
(astra_upstream) {
    reverse_proxy https://127.0.0.1:17443 {
        transport http {
            tls_trust_pool file /etc/caddy/astra-upstream.crt
        }
    }
}
```

#### 使用域名

将两个域名的 A 记录指向服务器的公网 IPv4，再加入以下站点配置并换成实际域名。Caddy 会为两个域名签发和续期公网 HTTPS 证书。[自动 HTTPS](https://caddyserver.com/docs/automatic-https)

```caddyfile
game.example.com {
    @operator path /v1/admin /v1/admin/*
    handle @operator {
        respond 404
    }
    handle {
        import astra_upstream
    }
}

ops.example.com {
    @api path /v1 /v1/*
    handle @api {
        import astra_upstream
    }
    handle {
        root * /var/www/astra-admin
        try_files {path} /index.html
        file_server
    }
}
```

#### 只有 IP

将下面的站点地址换成服务器的实际 IP，并和 `host.public_api` 一致。游戏客户端用同一个 IP 地址登录，浏览器打开根路径进入运营台。

```caddyfile
https://203.0.113.10 {
    tls internal
    @api path /v1 /v1/* /readyz /healthz
    handle @api {
        import astra_upstream
    }
    handle {
        root * /var/www/astra-admin
        try_files {path} /index.html
        file_server
    }
}
```

内测可用 `tls internal`。Caddy 的 Ubuntu systemd 服务默认将公开根证书放在 `/var/lib/caddy/.local/share/caddy/pki/authorities/local/root.crt`。把该文件加到测试设备的受信任根证书库，供浏览器和 Godot 客户端验证 HTTPS。用 `curl --cacert root.crt https://203.0.113.10/readyz` 可单独验证。[Caddy 本地证书](https://caddyserver.com/docs/running#local-https-with-systemd)

对公网玩家开放时，可以为稳定的公网 IP 申请 Let's Encrypt 受信证书。用支持 IP ACME 的 Caddy 版本，如 2.11.9，将 `tls internal` 替换为以下配置，由 Caddy 签发和自动续期。IP 证书使用有效期约六天的 `shortlived` 配置，签发与续期需要 CA 能访问这台服务器的验证端口。[Let's Encrypt IP 证书](https://letsencrypt.org/2026/01/15/6day-and-ip-general-availability) · [Caddy ACME 签发配置](https://caddyserver.com/docs/caddyfile/directives/tls#acme)

```caddyfile
tls {
    issuer acme https://acme-v02.api.letsencrypt.org/directory {
        profile shortlived
    }
}
```

### 验收

```sh
sudo caddy validate --config /etc/caddy/Caddyfile
sudo systemctl reload caddy
```

在浏览器打开运营台地址并用已初始化的用户名和密码登录。请求游戏 API 地址的 `/readyz` 确认可接房。Godot 客户端填游戏的 HTTPS 地址，通过账号大厅进房。使用服务器外的客户端实际加入一次房间，以检查公网 UDP 映射和 GNS 签发。

启用按真实客户端 IP 的认证限流时，将 Astra 实际看到的代理来源写入 `host.trusted_proxy_cidrs`。同机 Docker 网桥部署中，这通常是 Astra 所在网桥的网关 IPv4，用单地址 `/32`。更新配置后，用同一组 Compose 文件重建 `astra` 服务。[代理来源配置](CONFIGURATION.md#http-入口代理)

### 更新现有部署

将新包解压到原部署目录，继续使用原 Compose 项目名、`server/configs/compose.local` 及数据卷。更新整套或服务端包后，在部署目录重建镜像。

```sh
docker compose -f compose.yaml -f server/configs/compose.local/compose.public.yaml \
  up -d --build --wait
```

更新整套或仅运营台时，用新包中的 `admin/dist` 更新 Caddy 的站点目录 `/var/www/astra-admin`。

## 镜像和 CPU 架构

[Dockerfile](../../server/Dockerfile) 的构建和运行阶段使用 Ubuntu 24.04。Go 开服程序与包含 C++ 模拟和 GNS 的 `libastra_native.so` 在同一目标架构下构建，镜像附带该架构的运行库。直接从 Git 源码运行 Compose 时，Docker 默认按宿主架构构建。部署包中的 Compose 将 Astra 和迁移任务的镜像标签及平台固定到打包时选择的架构。

原生 ARM64 服务器是候选包的验收环境，可用同一份 Compose 验证迁移、`/readyz` 和真实客户端入房。在 x64 开发机上也可用启用 QEMU 的 Buildx 构建 ARM64 镜像。用于正式发布的多平台镜像可以把两份架构产物放到同一个注册表标签下，由 Docker 在拉取时选择。[Docker 多平台构建](https://docs.docker.com/build/building/multi-platform/)

## 容器验收

在 x64 Windows 的 Ubuntu 24.04 WSL Docker 上，从空卷验证了初始化、迁移与 HTTPS 就绪。两个 Windows SDK 客户端通过映射的 UDP 端口进入同一个 C++ 演练房间，收到模拟状态并恢复原席。排空后删除并重建容器，原账号、角色、农场种植记录和宿主日志卷保留，启用 Redis 的宿主也通过就绪检查。用错误的启动配置让迁移退出失败后，游戏宿主保持未启动。
