# HBot 名词表（Glossary）

本文档定义 HBot 的统一核心概念、架构分层术语与协作生态名词，确保文档、代码命名与日常沟通保持一致。与 `hbots` 相关的术语可同时参考 `hbots` 仓库的 `GLOSSARY.md`。

## 概念分层

```text
HBot（宿主二进制与控制面底座：hbot/cmd/hbot + hbot/internal/{localipc, server/*, client/*}）
  │  加载配置、调度 1..N 个 Bot 生命周期、迁移轻状态包、提供本机与远程 /v1/ops/* 控制面
  ├── 装配顶层凭据模块：secret/（SQLite WAL 逐条 AES-256-GCM + AAD + X25519 信封 + *secret.AuthInjector）
  ├── 装配可替换起步 MCP（顶层独立）：telegram/、notes/、workboard/、clock/
  └── 按配置直连外部标准 MCP 端点（hbots /mcp、独立 IM MCP Server、SaaS MCP 等）
  ▼
BotCore（*botcore.Instance，纯 Go 嵌入式单一主体微内核库，对外仅暴露根包）
  ├── Core（botcore/internal/core：Engine 双循环调度 / Inbox / EventTriage / Hooks / Routines / 预算护栏 / Model & MemoryStore & 消费端端口）
  ├── LLM（botcore/internal/llm：内置 OpenAI/Anthropic 兼容客户端）
  ├── Memory（botcore/internal/memory：轻状态包 SQLite WAL：timeline / summary / inbox / cursors / hooks / routines）
  └── MCP Engine（botcore/internal/mcp：纯双管标准 MCP：Tools + SEP-3415 Events）
  ▼
Contract（github.com/.../hbot/contract：仅依赖 Go 标准库的 SEP-3415 事件线协议模块）
```

---

## 一、架构与代码层术语

| 层级 | 中文名 | 英文 / 代码标识 | 职责与定义 |
| :--- | :--- | :--- | :--- |
| **装配宿主** | **应用装配层** | `App` (`hbot/internal/server/app`) | HBot 有状态总装配层：持有配置、`secret.Service`、`bots.Manager`，支持单 Bot 在线启停/重启与迁移。 |
| **控制面** | **Bot 调度器** | `Bots` (`hbot/internal/server/bots`) | 管理 `1..N` 个 Bot 实例的单体/全量启停、`.lock` 防双开与流式轻状态包迁移。 |
| **控制面** | **进程宿主** | `Host` (`hbot/internal/server/host`) | 管理常驻守护进程、`control.sock`（含 `/pair`）、可选 `ops_addr` HTTP 服务、日志与 `launchd`/`systemd` 托管。 |
| **控制面** | **远程运维接口** | `OpsAPI` (`hbot/internal/server/opsapi`) | 提供 `/v1/ops/*` 远程控制面、一次性内存配对码与 SHA-256 哈希存储的 Admin Token 鉴权。 |
| **客户端** | **远程运维客户端** | `OpsClient` (`hbot/internal/client/ops`) | 独立客户端包（禁引 `server/`），经 HTTP 与 `secret.Seal` 调用远程 `/v1/ops/*`。 |
| **安全隔离** | **凭据模块** | `Secret` (`secret/`) | 顶层独立模块（零仓库内依赖）：SQLite WAL 逐条 AES-256-GCM（AAD 绑定 `(owner,name)`）、X25519 信封与 `*secret.AuthInjector`（隐式满足 `botcore.HTTPAuthInjector`）。 |
| **内核门面** | **单 Bot 微内核** | `BotCore` (`botcore`, `*botcore.Instance`) | 对标 `botgate` 的纯 Go 嵌入式微内核库，对外仅暴露根包；内聚 `core`、`llm`、`memory`、`mcp`。 |
| **内核核心** | **核心引擎** | `Core` (`botcore/internal/core`, `*core.Engine`) | 单一主体运行时引擎：Actor 双循环、持久化 `inbox` 消费与休眠门禁、`EventTriage`、`HookRunner`、`RoutineExecutor`、预算控制，以及 `Model`/`MemoryStore`/消费端端口定义；禁止依赖同级 `internal/*` 与 `contract/`。 |
| **事件分流** | **分流端口** | `EventTriage` (`botcore/internal/core`) | 事件进入 `inbox` 时决定调度策略（`interrupt` / `inject` / `next_turn` / `passive` / `drop`）；默认极简，可选轻量小模型前台（`ModelTriage`）。 |
| **元能力** | **生命周期钩子** | `Hooks` (`before_system` / `before_wake` / `before_sleep`) | `botcore` 内核槽位，挂载任意标准 MCP Tool 或 `routine__*`；前两者注入上下文，后者返回非空文本即驳回休眠。 |
| **元能力** | **声明式组合宏** | `Routines` (`routine__<name>`) | `botcore` 内核提供的跨端点 JSON 步骤宏，0-Token 确定性串行执行并暴露为标准工具（复杂流程由 `hbots` `.star` 承担）。 |
| **模型接入** | **内置模型客户端** | `LLM` (`botcore/internal/llm`) | 内置于 `botcore` 的模型通信适配器（OpenAI `chat_completions`/`responses` 与 Anthropic Messages），支持 Option 替换。 |
| **状态存储** | **内核状态存储** | `Memory` (`botcore/internal/memory`) | 基于 `modernc.org/sqlite`（WAL）管理单一连续时间线、`timeline_summary`、`inbox`、`event_cursors`、`hooks` 与 `routines`。 |
| **协议引擎** | **MCP 客户端引擎** | `MCP Engine` (`botcore/internal/mcp`) | 纯双管 MCP 客户端引擎（`embedded` / `stdio` / `http`），负责 `Tools` 热发现路由与 SEP-3415 `Events` 采集拦截。 |
| **起步组件** | **Telegram 模块** | `Telegram` (`telegram/`) | 顶层平级官方起步模块，暴露 `telegram.message.received`（游标使用真实 `update.ID`）与 `send_message`；随时可删。 |
| **起步组件** | **笔记模块** | `Notes` (`notes/`) | 顶层平级官方起步模块，按名精确读改 Markdown 文档（如 `AGENTS.md`）并支持关键词搜索；随时可删。 |
| **起步组件** | **任务板模块** | `Workboard` (`workboard/`) | 顶层平级官方起步模块，持久化管理活跃任务真相卡片（`workboard.json`）；随时可删。 |
| **起步组件** | **时钟模块** | `Clock` (`clock/`) | 顶层平级官方起步模块，提供当前时间与持久化闹钟（单调游标 `clock.wakeup` 事件）；随时可删。 |
| **迁移单元** | **轻状态包** | `Light State Bundle` (`~/.hbot/bots/<bot_id>/`) | 单 Bot 可迁移目录，含 `manifest.json`、`state.db`、`memory/`、`workboard.json`、`clock.json`（不含凭据明文）。 |

---

## 二、核心概念与协议术语

| 术语 | 标识 / 字段 | 定义与作用 |
| :--- | :--- | :--- |
| **单一主体** | `Single Mind` | 一个 Bot 只有一个连续运行的意识与时间线，不再按聊天室切分 `SessionID`。 |
| **持久化收件箱** | `Inbox` (`unread` / `read` / `dead`) | 落盘进 `inbox` 并同事务推进上游 `cursor` 即视为触达签收；模型须显式调用 `inbox__mark_read` 确认后才批准休眠。 |
| **休眠门禁** | `Sleep Gate` | 模型输出 0 ToolCalls 时触发内置 `unread` 检查与 `before_sleep` Hooks；有非空提醒即驳回休眠并拉回循环。 |
| **MCP 事件扩展** | `io.modelcontextprotocol/events` | SEP-3415（Beta）主动事件扩展：经 `events/list` 探测，支持 `events/poll`（带游标长轮询）与 `notifications/events/*` 推送拦截。 |
| **事件游标** | `Event Cursor` (`cursor` + `eventId`) | 服务端定义的不透明进度书签与单条唯一 ID；落盘进 `inbox` 时同事务推进，实现断线补拉与幂等去重。 |
