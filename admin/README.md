# Astra Wanderer 运营台

运营台和游戏客户端各自部署。React 前端调用 Go 的 `/v1/admin`，用于管理房间、账号、聊天、赛季、赛事和运营配置。权限按 Go 后端的角色生效。

## 本地开发

先初始化 MySQL 并启动 Go 服务。设置环境变量 `ASTRA_MYSQL_DSN` 和 `ASTRA_ADMIN_PASSWORD` 后，在 `server` 目录创建首次登录的管理员。

```powershell
go run ./cmd/astra provision-admin -email ops@example.com -name AstraOps
```

安装 Node.js 22.12 或更新版本。在 `admin` 目录运行以下命令，再打开 Vite 输出的地址。

```powershell
npm ci
npm run dev
```

Vite 默认把 `/v1` 代理到 `http://127.0.0.1:7080`。用环境变量 `ASTRA_ADMIN_API` 指向本地开发用的其他 Go 地址。

## 部署

运行 `npm run build`，将 `dist/` 交给静态站点或反向代理提供 HTTPS。

- 同源部署时，将站点上的 `/v1` 反向代理到 Go。
- 跨域部署时，构建前设置 `VITE_API_URL` 为 Go 的 HTTPS 源，并为 Go 配置 `-admin-origin` 为运营台的 HTTPS 源。

运营访问令牌和刷新令牌只在当前页面的内存中保留，刷新页面需要重新登录。MySQL 和游戏宿主配置见 [持久化后端](../server/BACKEND.md)。

后端开启邮件找回后，运营账号也可以在登录页申请重置码。改密成功后需要重新登录。

运行多节点时，顶部的宿主选择框可切换房间、指标和节点排空操作。账号、聊天和审计等共享数据仍由同一个 MySQL 数据库提供。

运营可在「赛事」里设置赛程和冠军金币，在「运营配置」里发布带生效时间和玩家比例的 JSON 配置。两个页面都提供发布记录。服务端为创建赛事和发布配置保存审计。[赛事和发布协议](../server/BACKEND.md#公会赛事和配置发布)

在账号列表打开账号后，运营和管理员可选择任一角色，查看存档内容、资产流水、背包和战斗奖励收据。管理员可填入工单号、金币或物品、原因并确认补发。同一角色的同一工单可安全重试。请求结果不明确时，从原确认框重试，或再次填入相同工单和内容。收据编号会出现在角色流水和审计记录中。
