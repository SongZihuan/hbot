# HBot 名词表（Glossary）

本文档定义 HBot 的统一核心概念、架构分层术语与协作生态名词，确保文档、代码命名与日常沟通保持一致。与 `hbots` 相关的术语可同时参考 `hbots` 仓库的 `GLOSSARY.md`。

## 概念分层

```text
HBot（宿主二进制与控制面底座：hbot/cmd/hbot + hbot/internal/{localipc, server/*, client/*}）
  │  加载配置、调度 1..N 个 Bot 生命周期、迁移轻状态包、提供本机与远程 /v1/ops/* 控制面
  ├── 装配顶层凭据模块：secret/（SQLite WAL 逐条 AES-256-GCM + AAD + X25519 信封 + *secret.AuthInjector）
  ├── 装配可替换起步 MCP（顶层独立）：telegram/
  └── 按配置直连外部标准 MCP 端点（hbots /mcp、独立 IM MCP Server、SaaS MCP 等）
  ▼
BotCore（*botcore.Instance，纯 Go 嵌入式单一主体微内核库，对外仅暴露根包）
  ├── Engine（botcore/internal/engine：纯 Go 同步常驻主循环 + 统一待办队列 + cron + timeline + memory）
  ├── Store（botcore/internal/store：轻状态包持久化：SQLite WAL + memory/ Markdown）
  ├── LLM（botcore/internal/llm：内置 OpenAI/Anthropic 客户端 + WithGuard + sanitizeMessages）
  └── MCP Engine（botcore/internal/mcp：纯双管标准 MCP：Tools + SEP-3415 Events + CapabilityRegistry）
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
| **内核门面** | **单 Bot 微内核** | `BotCore` (`botcore`, `*botcore.Instance`) | 纯 Go 嵌入式微内核库，对外仅暴露根包；根包按接口装配 `engine`、`store`、`llm`、`mcp` 四个对称子包。 |
| **核心引擎** | **Engine 核心域** | `Engine` (`botcore/internal/engine`, `*engine.Engine`) | 仅依赖标准库的同步常驻主循环，内聚统一待办队列、定时唤醒 `cron`、`timeline` 与 `memory` 及内置工具集。 |
| **状态存储** | **Store 持久化层** | `Store` (`botcore/internal/store`, `*store.Store`) | 统一管理轻状态包：`state.db`（WAL，含 `timeline`、`todos`、`background_jobs`、`cron_jobs`、`event_cursors`）与 `memory/` Markdown 记忆文档，并自动迁移旧版 `inbox`、`todo.json`、`workboard.json`、`clock.json`。 |
| **模型接入** | **内置模型客户端** | `LLM` (`botcore/internal/llm`) | 内置 OpenAI（`chat_completions`/`responses`）与 Anthropic Messages 适配器，包含 `WithGuard` 带外护栏与 `sanitizeMessages` 线协议修复。 |
| **协议引擎** | **MCP 客户端引擎** | `MCP Engine` (`botcore/internal/mcp`) | 纯双管 MCP 客户端引擎（`embedded` / `stdio` / `http`），负责 `Tools` 热发现路由（`CapabilityRegistry`）与 SEP-3415 `Events` 采集拦截。 |
| **起步组件** | **Telegram 模块** | `Telegram` (`telegram/`) | 顶层平级官方起步模块，暴露 `telegram.message.received`（游标使用真实 `update.ID`）与 `send_message`；随时可删。 |
| **迁移单元** | **轻状态包** | `Light State Bundle` (`~/.hbot/bots/<bot_id>/`) | 单 Bot 可迁移目录，含 `manifest.json`、`state.db`、`memory/`（不含凭据明文；导入时兼容旧版 `todo.json` / `workboard.json` / `clock.json` 自动迁移）。 |

---

## 二、核心概念与协议术语

| 术语 | 标识 / 字段 | 定义与作用 |
| :--- | :--- | :--- |
| **单一主体** | `Single Mind` | 一个 Bot 只有一个连续运行的意识与时间线，不再按聊天室切分 `SessionID`。 |
| **统一待办队列** | `Todos` (`pending` / `done` / `abandoned` / `deferred`) | 合并原 `inbox` 与 `todo` 的单一 SQLite 队列。外部事件入队与推进上游 `cursor` 在同一事务完成；每条待办只能处理完清掉或挂 `cron` 延后并清掉。上一轮未处理的待办保留在队列中并在下一轮明确提醒，不设唤醒次数上限、死信或待办退避（空转由 LLM 层临时限流兜底）。 |
| **定时唤醒** | `Cron` (`cron_jobs` / `cron__*`) | 引擎内置的持久化延后待办机制，保存所有以后再做的事与兜底追问；到点原子写入 `todos` 并唤醒主循环（前台执行工具时同样触发突发思考）。旧版 `clock.json` 在升级到 schema v6 时自动迁入。 |
| **后台任务** | `Background Jobs` (`background_jobs` / `job__*`) | 前台超时或突发思考触发后继续在后台运行的工具调用，转后台时返回含 `job_id` 与 `status=running` 的回执；终态与重启中断均原子写入 `todos` 并唤醒主循环。 |
| **突发思考** | `Urgent Thinking` (`urgentCh`) | 前台有工具执行期间任意新事件入队时触发的打断机制：可转后台工具立即转后台并返回回执（并发上限满时取消并标注「副作用不确定」）；不可转后台工具立即取消不等待协程退出并标注「副作用不确定」；同一步剩余未执行调用写入配对跳过结果，随后立即处理新事件。 |
| **唤醒通道** | `wakeCh` (cap=1) | 后台事件源持久化入队后非阻塞发信号的容量 1 通道；主循环在队列空时阻塞等待，避免忙轮询与丢失唤醒。 |
| **长期记忆** | `Memory` (`memory/*.md`) | 内核一等能力，思考前自动置顶注入 `AGENTS.md` 与文件索引；暴露 `memory__*` 工具集供模型读写与检索。 |
| **MCP 事件扩展** | `io.modelcontextprotocol/events` | SEP-3415（Beta）主动事件扩展：经 `events/list` 探测，支持 `events/poll`（带游标长轮询）与 `notifications/events/*` 推送拦截。 |
| **事件游标** | `Event Cursor` (`cursor` + `eventId`) | 服务端定义的不透明进度书签与单条唯一 ID；落盘进 `todos` 时同事务推进，实现断线补拉与幂等去重。 |
