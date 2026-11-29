# Nakama JavaScript、Lua 与 Go 扩展能力对照

固定上游源码为 `e33f5e72`。本页从宿主实际安装到脚本对象上的名字核对服务端行为。已有 Go 方法的逐项说明见 [Go 扩展清单](NAKAMA_RUNTIME.md)。同一个创建房间或转账操作可由三种语言调用，验收一次底层行为，再分别核对实际开放的调用上下文。

## 核对范围

| 调用面 | 固定版本的实际入口 | 核对结果 |
| --- | --- | --- |
| JavaScript 的 `nk` | 175 个函数 | `mappings` 的 174 项加构造器单独安装的 `getSatori`。147 项有 Go `NakamaModule` 的同语义方法，26 项为两种脚本共享的宿主服务或工具，2 项为 JS 字符串与二进制转换。[构造器与导出表][js-nk] |
| Lua 的 `require("nakama")` | 202 个函数 | 147 项与上行的 Go 方法对应，26 项为共享工具，其余 29 项分别是 17 个注册入口及 12 个 Lua 调用辅助函数。[模块加载表][lua-nk] |
| JS 的 `initializer` | 187 个函数 | 包括 85 对玩家请求前后钩子及 17 个其他入口。后者包括读配置、RPC、实时消息前后钩子、权威房间、匹配结果、存储索引等。在 Go `Initializer` 接口的 203 个方法中可对到 185 个，实时前后钩子需要对齐语序。[初始化注册表][js-init] · [Go Initializer][go-init] |
| 权威房间 | JS 和 Lua 各 7 个生命周期回调，另有 4 个 dispatcher 方法 | 加入尝试、进出、循环、终止和 signal 与初始化共用 Go 的 7 类回调。立即广播、延迟广播、踢出和修改标签有独立语义。JS 在初始化时登记处理器，Lua 从房间模块表按名字取函数。[JS 登记][js-match] · [Lua 房间模块][lua-match] · [JS dispatcher][js-dispatch] · [Go 房间接口][go-match] |
| Satori 返回对象 | 两种脚本各 14 个方法，Go Satori 接口 15 个 | 两种脚本覆盖身份与属性、事件、实验、标记及覆盖值、线上活动和消息。Go 还开放 `ConsoleDirectMessageSend`。属于外部 LiveOps 供应器，选用相应产品时须以真实供应器联调验收。[JS 子表][js-satori] · [Lua 子表][lua-satori] · [Go 子接口][go-satori] |

方法名比较折叠大小写和下划线。`fileRead` / `file_read` 对应 Go 的 `ReadFile`，JS 上实际拼写为 `tournamentsRanksDisable` 的属性绑定到单数 `tournamentRanksDisable` 实现。两种脚本均可调用的 147 项涵盖账户、认证、群组、通知、房间、存储、钱包、榜单和赛事等。Go 模块独有的四个名字为 `GetFleetManager`、`GetFleetManagerByName`、`PurchaseValidate`、`SubscriptionValidate`。脚本仍有已知商店的具名校验函数。这里的对应关系是操作级对齐，参数缺省值、异常表示和数值精度仍须由具体接入方验证。[JS 导出][js-nk] · [Lua 导出][lua-nk] · [Go 模块][go-nk]

## 会改变调用结果的区别

| 使用场景 | 上游实际行为 | Astra 的 Go 接入与取舍 |
| --- | --- | --- |
| 客户端上报自定义事件 | JS 的 `registerBeforeEvent` 和 `registerAfterEvent` 接入玩家 Event API。前置可改写或拒绝请求，服务端强制标记 `external`，有订阅者时再交给事件处理器，最后调用后置。Go 具体 Initializer 实现了这两个方法，公开的 `runtime.Initializer` 接口没有声明它们。`RegisterEvent` 是事件消费者，调用时机不同。[注册位置][js-event] · [Go 实现][go-event] · [执行顺序][api-event] | 已实现玩家 `POST /v1/events` 与 Go `PublishRuntime`，来源由各自入口赋值。Go 扩展可改写或拒绝玩家请求、观察接收结果并异步消费。真实 PostgreSQL 会话和 HTTP 验证满队列返回 429 及两个用户身份。权威结算使用原有事务路径。[自定义平台事件](../PLATFORM_EVENTS.md) · [验收用例](../../../server/platform/backend/platform_events_test.go) |
| 注册请求拦截器 | Lua 以 `register_req_before/after(fn, id)` 注册，是否生效取决于宿主分派的 id。该版本 Lua 分派表在两个阶段各有 86 个玩家请求名，覆盖 `sessionlogout`。JS 宿主也能分派此名，但其公开 initializer 只暴露另外 85 对请求钩子。实时消息按标识走另一组注册方法。[Lua 注册][lua-hook] · [Lua 分派][lua-route] · [JS 分派][js-route] · [JS 实际导出][js-init] | 已启用的 REST 操作通过类型化登记器复核输入、权限、超时及已提交结果。GNS 动作和实际实时连接分别有自己的扩展入口。 [REST 覆盖](../OPERATIONS.md#现有-rest-入口) · [动作钩子](../../network/PROTOCOL.md#动作钩子) · [会话观察](../PLATFORM_EVENTS.md#认证实时会话的生命周期) |
| 初始化、RPC 和房间身份 | 调用上下文可携带执行模式、宿主、用户、会话、请求头、查询参数与追踪 ID，可用字段随调用来源变化。Lua `get_context()` 创建 run-once 模式的基础上下文，并没有当前玩家身份。Lua `run_once(fn)` 使用宿主 Lua 提供器的共享 `sync.Once`，多个 VM 共享这一次执行。JS 初始化函数直接接收初始化上下文。[Lua run_once / get_context][lua-once] · [Lua 提供器][lua-provider] · [JS 上下文][js-ctx] · [Go 上下文][go-ctx] | Go 宿主可在组装模块时直接初始化依赖。涉及跨宿主奖励、定时任务或迁移时，仍需事务、幂等键或租约提供相应保证。已认证玩家请求与宿主内部调用的身份在各自入口确定。 |
| 模块本地缓存 | 两种脚本各开放 `localcache get/put/delete/clear`。实际属性见导出表。每种语言的提供器构建自己的进程内缓存。读取时检查过期时间，TTL 为零表示无过期时间。重启会失去数据。[JS 缓存][js-cache] · [Lua 缓存][lua-cache] · [JS 提供器][js-provider] | 只有 Go 插件之间需要跨调用共享短期值时，才需要提供公共缓存 API。服务内已经能用显式依赖或局部缓存。权威存档与跨宿主消息继续使用各自的持久化和路由路径。 |
| SQL、HTTP、时间、编码及日志 | 26 个共享辅助入口由 4 个缓存方法、`sqlExec/sqlQuery/httpRequest` 和 19 个 UUID、编码、签名、散列、加解密及安全随机函数组成。JS 特有的两个 `nk` 方法为 `binaryToString/stringToBinary`。Lua 的 12 个非注册独有名字是 `get_config/get_context/run_once/time`、JSON 编解码、UUID 字节串双向转换、四级日志。JS 则另传 logger，initializer 提供读配置。[JS 辅助函数][js-nk] · [Lua 辅助函数][lua-nk] · [JS logger][js-log] | 已注册的 Go 回调接收上下文、已认证调用身份和类型化输入。模块可以在组装时通过闭包取得数据库、结构化日志和其他依赖。可信平台适配层可直接使用 Go 库。Astra 的确定性模拟通过输入取得外部结果，避免在模拟步里读取系统时间、请求网络或直接写库。[Go 回调签名][go-init] · [Astra 调度边界](../SCHEDULING.md) |

## 待验证的通用行为

1. **扩展入口的上下文。** 已验收玩家 RPC 的身份和授权、跨宿主信号的截止时间及真实实时会话。宿主生成的关联 ID 从已登记的 Go 操作及前后置钩子传到权威房间宿主。记录只携带有限的标识，验证原始请求头无法选择关联 ID。 [操作协议](../OPERATIONS.md) · [房间信号回归](../../../server/platform/backend/room_signal_postgres_test.go)
2. **指标和索引过滤。** 业务自定义计数器、仪表和直方图已按有界标签验收。存档过滤与排序支持对象值和数据库元数据，并验证回填与事务回滚。依赖外部时间和动态数据的索引需要项目指定失效与重投影规则。 [业务指标](../BACKEND.md#业务自定义指标) · [索引验收](../../../server/platform/backend/storage_index_filters_postgres_test.go)

## 复核方式

在 Nakama 检出目录执行下面的 Python。它直接读取指定 Git 对象的导出表，覆盖构造器额外安装的方法，并独立检查两种语言与 Go 模块的交集。Go 的对照只读锁定依赖的公共接口声明。统计跳过底层数据库、虚拟机、标准库实现，以及日志字段、返回 DTO 和配置对象的属性。

```python
import re
import subprocess

rev = "e33f5e72"
def source(path):
    return subprocess.check_output(["git", "show", f"{rev}:{path}"]).decode()

def section(text, start, end):
    return text.split(start, 1)[1].split(end, 1)[0]

def exports(text, start, end):
    return set(re.findall(r'^\s*"(\w+)"\s*:\s*(?:im|n)\.', section(text, start, end), re.M))

js = source("server/runtime_javascript_nakama.go")
init = source("server/runtime_javascript_init.go")
lua = source("server/runtime_lua_nakama.go")
api = source("vendor/github.com/heroiclabs/nakama-common/runtime/runtime.go")
js_names = exports(js, "func (n *RuntimeJavascriptNakamaModule) mappings(", "\n}")
js_names.update(re.findall(r'call\.This\.Set\("(\w+)"', section(js, "func (n *RuntimeJavascriptNakamaModule) Constructor(", "\n}")))
lua_names = exports(lua, "func (n *RuntimeLuaNakamaModule) Loader(", "mod := l.SetFuncs")
init_names = exports(init, "func (im *RuntimeJavascriptInitModule) mappings(", "\n}")
go_names = set(re.findall(r'^\s*(\w+)\(', section(api, "type NakamaModule interface {", "\n}"), re.M))

def canonical(name):
    key = name.lower().replace("_", "")
    return {"fileread": "readfile", "tournamentsranksdisable": "tournamentranksdisable"}.get(key, key)

go = set(map(canonical, go_names))
print(len(js_names), len(init_names), len(lua_names), len(go_names))  # 175 187 202 151
for exported in (js_names, lua_names):
    print(len(go.intersection(map(canonical, exported))))           # 147
```

此页核对上游静态可调用表和重点分派路径。Astra 通过 Go 接入可复用能力。内置 JS/Lua VM 和该类运行时插件部署属于项目范围外。外部 Satori、Fleet、支付供应器的内部实现与真实渠道验收独立登记。[联机实现范围](../ARCHITECTURE.md#联机实现范围)

[js-nk]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_javascript_nakama.go#L131-L328
[lua-nk]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_lua_nakama.go#L140-L349
[js-init]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_javascript_init.go#L102-L300
[go-init]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/vendor/github.com/heroiclabs/nakama-common/runtime/runtime.go#L319-L965
[go-nk]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/vendor/github.com/heroiclabs/nakama-common/runtime/runtime.go#L1223-L1406
[js-match]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_javascript_init.go#L1753-L1781
[lua-match]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_lua_match_core.go#L126-L211
[js-dispatch]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_javascript_match_core.go#L175-L183
[go-match]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/vendor/github.com/heroiclabs/nakama-common/runtime/runtime.go#L1003-L1018
[js-satori]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_javascript_nakama.go#L9494-L9516
[lua-satori]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_lua_nakama.go#L11784-L11805
[go-satori]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/vendor/github.com/heroiclabs/nakama-common/runtime/runtime.go#L1519-L1535
[js-event]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_javascript_init.go#L1239-L1245
[go-event]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go.go#L3393-L3439
[api-event]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/api_event.go#L28-L70
[lua-hook]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_lua_nakama.go#L412-L481
[lua-route]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_lua.go#L248-L255
[js-route]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_javascript.go#L890-L897
[lua-once]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_lua_nakama.go#L715-L749
[lua-provider]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_lua.go#L130-L134
[js-ctx]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_javascript_context.go#L45-L94
[go-ctx]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_go_context.go#L26-L65
[js-cache]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_javascript_localcache.go#L36-L112
[lua-cache]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_lua_localcache.go#L35-L112
[js-provider]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_javascript.go#L780
[js-log]: https://github.com/heroiclabs/nakama/blob/e33f5e72c6fe82c45dc62a7a7bcee28a6647378e/server/runtime_javascript_logger.go#L69-L162
