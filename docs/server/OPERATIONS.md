# 具名操作与运营调用

游戏模块用 `backend.NewOperation[输入, 输出]` 声明具名操作、输入 JSON Schema、示例和 Go 函数，启动时把定义传给 `APIOptions.Operations`。平台负责玩家认证、严格输入校验、超时和错误响应。正常玩家调用 `POST /v1/rpc/{id}`，正文是该操作的 JSON 对象。C# 可以用 `CallRpcAsync<TRequest, TResponse>` 接入。[注册代码](../../server/platform/backend/operations.go) · [实际玩法注册](../../server/game/operations.go) · [C# SDK](../../client/network/Astra.Network/BackendClient.Operations.cs)

`APIOptions.OperationHooks` 接收 `NewOperationHook` 生成的同类型钩子。前置钩子可拒绝或调整输入，调整后再次检查契约。后置钩子在操作完成后观察结果，修改与失败不会改动玩家收到的结果。需持久投递的副作用使用现有事务和 outbox。角色创建与存档槽目录已通过登记接入各自的原 HTTP 路径，其他 REST 入口和 GNS 动作已有各自处理链路。

## 运营台

「接口操作」从 `/v1/admin/operations` 获取可见目录，同一注册表在 `/v1/admin/operations/openapi.json` 生成 OpenAPI。目录要求 `operations.read`。允许调用的操作需要同时具备 `operations.invoke` 及操作自己的领域读取权限。涉及玩家账号还需要 `accounts.read`。

`POST /v1/admin/operations/{id}/invoke` 提交 `reason`、`input`，以及操作要求时的 `target_account_id`。它调用明确登记为可运营执行的只读操作，并区分登录的运营账号和被查询的玩家。审计保存操作、目标、原因和结果状态。角色创建当前只显示契约。存档槽目录查询返回槽位和版本等元数据。[双宿主回归](../../server/platform/backend/operations_postgres_test.go)
