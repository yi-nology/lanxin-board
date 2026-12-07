# 关注规则配置

lanxin-board 默认只把「告警」「@我」「私聊待回复」放进看板。不同团队/个人的
关注点不同，可以用规则文件覆盖默认值，而不改代码。

## 文件与生效

- 路径：`~/.lanxin-board/rules.yaml`（与 `board-token` 同级；`store.dsn` 改到
  其他目录时，规则文件跟着数据根目录走）。
- 不存在时使用内嵌默认规则；存在时**以默认值为基础**，文件中出现的键覆盖，
  未出现的键保留默认值。切片是整值替换，不与默认列表合并。
- 严格模式：未知键、非法正则、非法 duration 都会拒绝加载，daemon 启动失败并
  给出具体键名。
- 通过设置页/API 保存会**热替换**规则引擎，下一轮同步生效；直接手改文件后需要重启 daemon。
- 命令：

```bash
lanxin-board rules path       # 打印规则文件路径
lanxin-board rules show       # 打印当前文件；不存在时打印内嵌默认规则
lanxin-board rules init       # 写入一份带注释的默认规则（已存在不覆盖）
lanxin-board rules validate   # 按 daemon 同样的严格模式校验
```

看板「设置 → 关注规则」也可以直接编辑并保存（`GET/PUT /api/rules`）；保存时会
先按同样严格模式校验，通过后原子写入，并热替换规则引擎（下一轮同步生效）。
设置页默认是**分组可视化表单**：静音、关注对象、告警/@我、待回复、动态分别成组；会话字段可以直接从最近会话选择（自动写成精确 chatID 正则），也可以手动输入关键词/正则。保存时保留化解/归并/结束语等高级字段。
上方的「运维/个人/发布」预设卡片可以直接应用（会覆盖当前规则，需确认）。
「高级 YAML / 预设」里可以编辑完整规则，或一键填入运维/个人/发布示例，仍需点击保存。
AI 客户端可通过 MCP `lanxin_rules`（get/set/reset，set/reset 必须 confirm=true）
读取/修改规则；`lanxin-rule-builder` prompt 固化了「先读、提最小改动、用户确认后保存」的流程。

示例规则在 [`examples/rules/`](../examples/rules/)：`ops.yaml`（运维）、
`personal.yaml`（个人降噪）、`release.yaml`（发布/上线）。

## 字段

所有 `*_patterns` / `*_allow` / `*_deny` / `mute_*` / `exclude_*` 都是 Go 正则：

- chat 规则同时匹配 **chatID** 和 **会话名**；
- sender 规则匹配发送人显示名；
- text 规则匹配消息正文。

| 字段 | 作用 |
| --- | --- |
| `alert_senders` | 这些发送人的消息直接算告警（精确匹配） |
| `alert_patterns` | 正文命中任一项算告警 |
| `resolve_patterns` | 成功/恢复消息；用于化解对应告警 |
| `correlation_patterns` | 从正文提取归并键，必须含至少一个捕获组 |
| `correlation_prefix` | 归并键前缀，默认 `pipeline:` |
| `mention_pattern` | 覆盖默认的「@本人显示名 + 边界」@我 判定 |
| `close_patterns` | 私聊最后一条命中时不生成待回复（结束语/纯链接） |
| `max_age` | 规则层的待回复时效；daemon 下被 `config.yaml` 的 `pending.max_age` 覆盖 |
| `follow_senders` | 关注的人：这些发送人的消息进入「关注」条目（任何会话） |
| `follow_chats` | 关注的群：这些会话的全部发言进入「关注」条目 |
| `follow_chat_members` | 群内关注成员：`[{chat, members}]`，只在指定群关注指定发送人 |
| `follow_apps` | 关注的应用/机器人：匹配会话名/ID 或发送人，生成「应用」条目 |
| `mute_chats` | 全局静音：这些会话不新建 alert/mention/follow/pending |
| `mute_senders` | 全局静音：这些发送人不新建关注/待回复 |
| `mute_patterns` | 全局静音：正文命中不新建关注/待回复 |
| `alert_chat_allow` | 非空时，只有匹配的会话才产生告警 |
| `alert_chat_deny` | 匹配的会话永不产生告警（优先于 allow） |
| `mention_chat_allow` | 非空时，只有匹配的会话才产生 @我 |
| `mention_chat_deny` | 匹配的会话永不产生 @我（优先于 allow） |
| `pending.sender_deny` | 这些发送人的私聊最后一条不生成待回复 |
| `pending.text_deny` | 正文命中不生成待回复 |
| `activity.exclude_chats` | 动态视图隐藏这些会话的消息 |
| `activity.exclude_senders` | 动态视图隐藏这些发送人的消息 |
| `activity.exclude_patterns` | 动态视图隐藏正文命中的消息 |

### 关注对象的语义

`follow_senders`、`follow_chats`、`follow_chat_members` 命中后创建
`kind=follow` 的「关注」条目；`follow_apps` 创建 `kind=app` 的「应用」条目。
两者都和告警、@我 并列显示在关注页，可分别筛选。macOS 下概览页还会显示
「关注的应用」通知面板，直接从本机通知中心读取关注应用的通知（只读、不落库），
用于覆盖统一认证平台这类不进入 `chats/fetch` 的应用/公众号消息。关注应用的消息优先于
告警/@我 归类，避免同一条消息出现两次。
已命中告警/@我 的消息不会重复创建关注条目；本人回复后关注条目自动完成。
全局 `mute_*` 优先于关注。`follow_chats` 关注整个群时消息量可能很大，建议
在忙群使用 `follow_chat_members` 只关注关键成员。

```yaml
follow_senders: ['张总', '客户经理']
follow_chats: ['^重要客户群$']
follow_chat_members:
  - chat: '^客户项目群$'
    members: ['王总', '李经理']
follow_apps: ['统一安全认证平台', '流水线机器人']
```

### 静音的语义

`mute_*` 只阻止**新建**条目；已有条目仍可通过本人回复、成功消息或手动操作
正常化解。`activity.exclude_*` 只影响动态列表的展示，不影响消息入库、搜索、
待回复上下文或 MCP 的 `lanxin_search`。

### 配置优先级

待回复时效：`config.yaml` 的 `pending.max_age`（非零）> `rules.yaml` 的
`max_age` > 默认 `72h`。其他规则只有 `rules.yaml` 一个来源。

## 示例

### 运维：只看生产告警，静音观测群

```yaml
alert_chat_allow: ['^【生产告警】', '^Prod-']
mute_chats: ['^【观测-告警】']
activity:
  exclude_chats: ['^【观测-告警】']
  exclude_patterns: ['^心跳', '^巡检正常']
```

### 个人：降噪，不看机器人播报

```yaml
mute_senders: ['^CI 机器人$', '^日报机器人$']
pending:
  sender_deny: ['^noreply$', '^no-reply$']
  text_deny: ['^广告', '^推广']
activity:
  exclude_patterns: ['^\[自动\]']
```

### 发布：关注上线/回滚关键词

```yaml
alert_patterns: ['上线', '发布', '回滚', 'rollback', 'release']
alert_chat_allow: ['^发布群$', '^Release-']
resolve_patterns: ['上线成功', '回滚完成', 'released']
correlation_patterns: ['release/([A-Za-z0-9._-]+)']
correlation_prefix: 'release:'
```

## 给其他项目复用

规则引擎在 `internal/rules`，只依赖 `store.Message/Item`；`Config` 与匹配逻辑
可以独立测试。`rules.Engine` 提供：

- `HandleMessage`：告警/@我 生成与化解；
- `RefreshPending` / `ExpirePending`：待回复生命周期；
- `FilterActivity`：动态过滤。

如果要移植到别的消息源，只需要实现 `ItemStore` 接口，把消息转成
`store.Message`；规则文件本身不依赖蓝信。`examples/rules/` 可直接作为团队
预设复制使用。