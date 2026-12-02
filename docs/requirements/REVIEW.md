# 玩法需求核对记录

逐个核对玩法子单元，记录需求文档、服务端实现和设计预期之间的差异与待确认规则。

## 账号与游戏会话

### 首轮试玩的账号开通

**待确认**（代码基线 `4040f01`）

玩法需求约定首轮试玩由运营预先开通正式账号，向玩家交付服务地址、用户名和密码。服务端文档同时列出了玩家自助注册和运营开通两个入口。首轮试玩的自助注册开放范围待确认。[账号需求](ACCOUNTS.md) · [注册和试玩开通](../server/ACCOUNTS.md#注册和试玩开通)

当前 Astra 服务端挂载了 `POST /v1/accounts`，玩家可以在登录前提交用户名、密码和展示名创建正式账号，邮箱选填。Godot 登录页提供「注册账号」入口。[服务端装配](../../server/platform/backend/http.go#L223) · [注册接口](../../server/platform/httpapi/sessions/password.go#L47) · [登录页](../../client/game/BackendLobby.tscn#L98)

运营开通调用 `POST /v1/admin/accounts`，要求 `accounts.create` 权限，写入操作审计。两个入口各自在创建账号的事务中使用同一套初始化逻辑，创建主角、个人世界和玩家存档。[运营入口](../../server/platform/backend/operator_accounts.go#L48) · [账号创建](../../server/platform/application/playeraccounts/provision.go#L28) · [新玩家初始化](../../server/game/player_save.go#L101)

首轮试玩时，知道服务地址的玩家可以直接自助注册，还是每个试玩账号都由运营开通？
