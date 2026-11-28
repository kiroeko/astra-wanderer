# 运营人员与邀请

管理员在运营台的「运营人员」页面签发邀请、查看状态和移除运营权限。邀请填写尚未使用的用户名，邮箱可以省略。角色可选版主或运营，可附带权限模板和强制绑定验证器。已有玩家账号通过账号页调整角色，可以继续用原来的邮箱登录运营台。[权限模板](OPERATOR_ACCESS.md) · [Nakama 用户管理参考](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_user.go)

签发成功时显示一次邀请码，有效期为 24 小时。通过私下渠道交给被邀请的人。对同一用户名重新签发会替换原码和撤销用的邀请 ID。列表只显示未过期邀请，响应里省略邀请码。PostgreSQL 保存码的摘要。

被邀请的人在运营台登录页选择「接受运营邀请」，输入邀请码并设置密码。成功后使用用户名和新密码登录，填写过邮箱的账号也可用邮箱登录。要求二次验证的账号在第一次运营登录前绑定验证器。接收邀请及验证器设置的宿主需配置同一部署的验证器密钥。附带模板的邀请记录签发时的修订。模板更新或删除后需重签。若用户名或选填的邮箱已被使用，兑换返回冲突，保留已有账号。[二次验证配置](BACKEND.md#运营二次验证)

## HTTP 接口

| 请求 | 参数与结果 |
| --- | --- |
| `POST /v1/admin/staff/invitations` | 管理员传 `username`、`display_name`、`role`，可传 `email`、`template` 和 `mfa_required`。返回 201 和 `invitation`、`code`。 |
| `GET /v1/admin/staff/invitations` | 管理员按 `after`、`limit` 分页读取未过期邀请。响应的 `next` 供续页使用。 |
| `DELETE /v1/admin/staff/invitations/{id}` | 管理员撤销指定邀请。原邀请 ID 无法撤销重新签发的邀请。 |
| `POST /v1/admin/staff/invitations/redeem` | 被邀请的人提交 `code` 和 `password`。成功返回 204。并发兑换只有一次成功。 |
| `GET /v1/admin/staff` | 管理员分页查看运营人员。结果含角色、模板、验证器和待重置密码状态。 |
| `GET /v1/admin/staff/{account}` | 管理员读取指定运营人员的详情。 |
| `DELETE /v1/admin/staff/{account}` | 管理员移除低权限人员的运营资格。撤销运营会话和运营专用安全设置，账号退回玩家角色，游戏会话和角色存档继续有效。 |

签发、兑换、撤销和移除运营资格的成功记录与操作同事务提交。测试覆盖双宿主并发、重签、过期、强制验证器、撤权与玩家账号的边界。[验收](../../server/platform/backend/operator_staff_postgres_test.go)
