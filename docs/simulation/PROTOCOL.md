# 角色属性与 Buff 数据协议 v1

这份协议约定策划导出、存档适配、客户端和服务端交给 `astra_sim` 的属性数据。`version` 固定为 `1`，对应 `astra::sim::attribute_protocol_version`。适配层按本文解码，再构造 `AttributeCatalog`、`ActorDescription` 和 `BuffDefinition`。下面用 JSON 表示字段及取值，数据库和网络可以使用对应的存储类型。

NPC 行为树配置遵循同一 v1 维护约定，任务目录和树配置的字段见 [行为树输入协议](BEHAVIOR_TREE.md#输入协议-v1)。

## 属性目录与角色实例

每个目录条目由 `name` 和 `type` 声明。`name` 是区分大小写的非空字符串，同一目录内唯一。`ActorDescription.attributes` 列出该实例拥有的属性，每项提供 `name` 和 `base`。每个名字必须已注册，在同一实例内只能出现一次。属性名用于持久化和传输，`AttributeId` 用于库内索引。

| `type` | JSON 值 | C++ 值 | Buff 操作 |
| --- | --- | --- | --- |
| `integer` | 有符号 32 位整数 | `std::int32_t` | `flat`、`basis_points` |
| `decimal` | 十进制字符串，如 `"12.500"` | `FixedPoint{12500}` | `flat`、`basis_points` |
| `boolean` | `true` 或 `false` | `bool` | `set` |
| `string` | UTF-8 字符串，可为空 | `std::string` | `set` |

适配层按目录类型解码 `base`、边界和 Buff 参数。数值、布尔值和字符串保留各自的类型，例如整数 `1`、布尔 `true` 和字符串 `"1"` 是三种不同的输入。每个目录条目都必须显式声明 `type`。

`decimal` 使用 `-?[0-9]+(\.[0-9]{1,3})?` 形式。适配层按十进制补齐到三位，用有符号 32 位整数保存千分单位。数值范围为 `-2147483.648` 至 `2147483.647`。超出范围或精度的输入应在解码时报告错误。整数和小数可选填同类型的 `minimum` 和 `maximum`，边界为闭区间，省略的边界取类型极值。基础值必须在范围内。布尔值与字符串省略这两个字段。

```json
{
  "version": 1,
  "attribute_catalog": [
    {"name": "attack_power", "type": "decimal", "minimum": "0.000", "maximum": "100.000"},
    {"name": "inventory_slots", "type": "integer", "minimum": 0, "maximum": 100},
    {"name": "can_cast", "type": "boolean"},
    {"name": "display_name", "type": "string"}
  ],
  "actor": {
    "attributes": [
      {"name": "attack_power", "base": "12.500"},
      {"name": "inventory_slots", "base": 20},
      {"name": "can_cast", "base": true},
      {"name": "display_name", "base": "Ranger"}
    ]
  },
  "buff": {
    "type": 1,
    "modifiers": [
      {"attribute": "attack_power", "flat": "0.750", "basis_points": 1000},
      {"attribute": "inventory_slots", "flat": 4},
      {"attribute": "can_cast", "set": false},
      {"attribute": "display_name", "set": "Wolf"}
    ],
    "duration_ticks": 2,
    "priority": 1
  }
}
```

## Buff 的应用与计算

`modifiers[].attribute` 指向目标 Actor 已有的属性。`integer` 和 `decimal` 接受同类型的 `flat`，也可加有符号 32 位整数 `basis_points`。两者均可省略，缺省为零。先加总固定值，再乘以非负系数 `max(0, 10000 + 总基点) / 10000`，最后向零取整到该类型的最小单位并限制到目录范围。基点 `100` 表示 `1%`。小数属性须在整数千分单位上完成计算，上例的攻击力从 `12.500` 变为 `14.575`。

`boolean` 和 `string` 用同类型的 `set` 覆盖有效值，`false` 和空字符串都是有效覆盖。覆盖项省略 `flat`，`basis_points` 为零，可省略。多个有效 Buff 覆盖同一属性时，采用 `priority` 较高的值，同优先级采用较小的 `BuffHandle`。同一 Buff 内重复覆盖同一属性时取先声明的项。覆盖移除后重新选取有效值，所有覆盖移除后读到最新的基础值。

`BuffDefinition.type` 是无符号 32 位 Buff 标识，应用时由调用方另外提供无符号 64 位 `source`。叠层按 `(type, source)` 计数，`max_stacks` 为正的无符号 32 位整数，默认 `1`。达到上限时刷新最早施加的一层，同 tick 内优先刷新句柄较小的一层。若新上限低于已有层数，先移除最早的多余层。`exclusive_group` 为无符号 32 位整数，默认 `0`。同一非零互斥组只启用最高优先级的 Buff，同优先级选较小的句柄。`priority` 为有符号 32 位整数，默认 `0`。暂时被压制的 Buff 继续计时。

`duration_ticks` 为正的无符号 32 位整数，省略时持续到显式移除。在 tick `t` 成功施加持续 `n` tick 的 Buff 后，效果立即生效，有效区间为 `[t, t + n)`。`advance_to(tick)` 移除所有到期 tick 小于或等于 `tick` 的 Buff，并更新有效属性。

直接驱动 `ActorStore` 时，进入一个 tick 先调用 `advance_to(tick)`。同 tick 内的施加、移除和基础值更新按调用顺序立即生效。该顺序随指令一起记录和重放。`priority` 用于选择互斥和覆盖的生效项。移动和攻击如何纳入这一顺序，见 [对打原型的 tick 顺序](README.md#对打原型的-tick-顺序)。

`base(name)` 与 `effective(name)` 分别返回基础值和有效值，两者均保持属性声明的类型。缺字段返回 `std::nullopt`。

## 校验与维护

| 错误码 | 含义 |
| --- | --- |
| `invalid_definition` | 空属性名、缺少或无效的类型、无效边界 |
| `duplicate_definition` | 目录重复注册属性名 |
| `duplicate_actor_attribute` | 角色实例重复声明属性名 |
| `unknown_attribute` | 目录查不到该属性 |
| `attribute_not_owned` | 目录有该属性，目标 Actor 的属性清单缺少它 |
| `value_out_of_bounds` | 基础值超出声明范围 |
| `type_mismatch` | 属性值或 Buff 参数的类型和声明不符 |
| `invalid_modifier` | 该类型不支持所选的 Buff 操作，或混用了数值调整与覆盖 |

上表的错误通过 `AttributeError` 携带字段名。创建 Actor 与应用 Buff 均在提交前完成校验，Buff 多项修改有任一错误时整次应用失败。无效的持续时间、叠层上限会抛出 `std::invalid_argument`，无法表示的到期 tick 会抛出 `std::overflow_error`。

项目上线前统一使用 v1。字段、类型或计算规则有变化时，直接更新本文、C++ 接口、调用方和回归测试。客户端和服务端用同一份当前定义和属性目录解码，并按相同的 tick 和指令顺序运行模拟。
