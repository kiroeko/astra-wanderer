# 运营权限模板

权限模板将运营账号限制在指定操作内。管理员可在「权限模板」创建和修改模板，在「账号」详情应用模板。版主和运营的角色决定权限上限，模板只在该范围内授予操作。例如给版主分配一个包含 `chat.read` 和 `audit.read` 的模板，实际只生效 `chat.read`，因为审计最低要求运营角色。账号使用角色默认权限时可执行该角色原有的操作。[操作键和角色上限](../../server/platform/backend/operator_acl.go) · [Nakama 模板参考](https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/console_template.go)

已分配的模板在任何宿主对下一次请求生效，包括使用已经签发的运营凭证。只读权限与修改、删除权限分别授予。管理员保留角色变更、二次验证策略、密码重置、资产补发和模板管理权限。账号降级为玩家后，已有绑定保留，管理员可显式清理。运营权限只接受运营会话，游戏会话使用自己的独立授权。

账号目录和基础详情用 `accounts.read`，最低角色为版主。用户名和邮箱验证状态用 `accounts.identity`，好友关系查询和解除分别用 `accounts.social.read` 与 `accounts.social.write`，这三项最低角色均为运营。[账号和社交权限](SOCIAL.md#运营账号和社交关系)

编辑玩家显示名使用 `accounts.profile.write`，最低角色为运营。权限模板可单独授予，与查看登录标识的权限相互独立。[资料编辑与修订](ACCOUNTS.md#公开资料编辑)

玩家归档用 `accounts.export`。提交注销和查询进度用 `accounts.delete`。两项最低角色均为管理员，并要求运营会话。[运营账号归档与注销](ACCOUNTS.md#运营导出与注销)

开通试玩账号与初始角色使用 `accounts.create`，最低角色为管理员。[注册和试玩开通](ACCOUNTS.md#注册和试玩开通)

预览归档、覆盖玩家自有数据以及创建新账号使用 `accounts.import`，最低角色为管理员。[归档导入](ACCOUNTS.md#导入账号归档)

存档浏览、详情与索引使用 `storage.read`，最低角色为运营。跨账号创建和修改使用 `storage.write`，删除使用 `storage.delete`，最低均为管理员。[运营存档管理](DATA.md#运营存档管理)

聊天查阅用 `chat.read`，按消息 ID 撤回用 `chat.delete`，最低角色均为版主。访问指定私聊时还需 `chat.private`。按时间区间清理还需 `chat.purge`。额外权限的最低角色均为运营。[运营聊天审核](BACKEND.md#运营聊天审核)

公会查询及成员反查使用 `guilds.read`，编辑资料、成员和会长使用 `guilds.write`，最低角色为运营。解散用 `guilds.delete`，导出用 `guilds.export`，最低角色为管理员。[公会运营](GUILDS.md#运营查询)

公告历史和玩家通知分别用 `announcements.read`、`notifications.read`，最低角色为运营。发布用 `announcements.send`，撤回用 `notifications.delete`，最低角色均为管理员。[公告与玩家通知](BACKEND.md#运营公告与玩家通知)

玩家分群的目录和人数使用 `segments.read`，最低角色为运营。查看成员还需 `accounts.read`。配置发布编辑器通过 `configs.read` 获取分群目录，发布仍需 `configs.write`。[分群接口](CONFIGURATION.md#玩家分群)

分数榜和赛事榜使用 `rankings.read`，最低角色为运营。建榜和修正成绩使用 `rankings.write`，删榜、移出成绩或取消参赛资格使用 `rankings.delete`，最低角色均为管理员。[分数榜](LEADERBOARDS.md#运营管理) · [赛事榜](TOURNAMENTS.md#运营排行管理)

模式胜场榜与历史赛季也使用 `rankings.read`。角色和账号的资产对账报告使用 `characters.read`，最低角色为运营。确认修复余额使用 `characters.reconcile`，最低角色为管理员。[角色资产对账](BACKEND.md#角色资产对账)

渠道订单、订阅和对账的读取使用 `purchases.read`，最低角色为运营。重新查询或重试使用 `purchases.reconcile`，发起整单退款使用 `purchases.refund`，两类操作也要求读取权限并记录审计。[退款、订阅与对账](COMMERCE.md)

宿主资源读数使用 `metrics.read`，最低角色为运营。开始、读取、停止和下载 CPU 采样使用 `hosts.profile`，最低角色为管理员。[宿主 CPU 采样](HOST_RESOURCES.md#go-cpu-采样)

## HTTP 接口

| 请求 | 用途 |
| --- | --- |
| `GET /v1/admin/access` | 当前运营会话的 `role`、可选 `template` 和有效的 `permissions`。 |
| `GET /v1/admin/modes` | 返回可选玩法的公共描述，便于只管理赛季或赛事的运营账号使用。 |
| `GET /v1/admin/acl/templates` | 管理员列出模板和可授予操作。可用 `after` 和 `limit` 按模板键分页，下一页使用 `next`。 |
| `POST /v1/admin/acl/templates` | 管理员提交 `key`、`name`、可选 `description` 和 `permissions` 数组。空数组可以用于暂时撤下该账号的运营权限。 |
| `PUT /v1/admin/acl/templates/{key}` | 管理员提交完整模板和上一次读取的 `revision`。成功返回新的修订。 |
| `DELETE /v1/admin/acl/templates/{key}?revision=…` | 管理员删除指定修订的模板。模板仍有账号引用时返回 409。 |
| `PATCH /v1/admin/accounts/{account}/access` | 管理员为低权限运营账号分配模板。请求传 `previous` 和 `template`。`template` 为空时恢复角色默认权限，`previous` 必须匹配当前绑定。 |

修改和删除用修订防止覆盖已经更新或同名重建的模板。模板操作和账号绑定的成功记录与业务写入同事务提交。客户端应以实际请求结果为准，React 运营台会定期刷新自身权限。[双宿主验收](../../server/platform/backend/operator_acl_postgres_test.go) · [运营人员与邀请](OPERATOR_STAFF.md)
