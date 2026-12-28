# HBot 架构设计文档

HBot 是一个由多个独立 Go 模块组成的扁平 Go workspace（`go.work`）项目，围绕**单一主体（Single Mind）**单 Bot 微内核 `botcore` 与**纯双管标准 MCP（入：`Events`，出：`Tools`）**，采用「**契约独立、内核极简零业务耦合、Tool 即 Hook 自编排、起步模块可删除替换、单一宿主装配、零 `hbots` 耦合**」的分层架构。

设计哲学与业务愿景见 [VISION.md](./VISION.md)，核心术语定义见 [GLOSSARY.md](./GLOSSARY.md)。

---

## 1. 总体分层与模块拓扑

```text
hbot/ （唯一宿主二进制与控制面底座：cmd/hbot + internal/{localipc, server/*, client/*}）
  ├── 装配顶层凭据模块 secret/（SQLite WAL 逐条 AES-256-GCM + AAD + X25519 信封 + AuthInjector）
  ├── 装配可替换起步 MCP 组件（顶层平级独立模块，经 net.Pipe 内嵌标准 MCP 传输，随时可删换）
  │     ├── telegram/              telegram.message.received Event + send_message Tool
  │     ├── notes/                 Markdown 文档精确读改 + 关键词搜索
  │     ├── workboard/             活跃任务真相卡片（workboard.json）
  │     └── clock/                 当前时间与持久化闹钟（clock.wakeup Event）
  ├── 嵌入 botcore/（纯 Go 嵌入式单一主体微内核库，仅暴露根包）
  │     ├── internal/core/         核心引擎 Engine（Actor 双循环 / Inbox / Triage / Hooks / Routines / 预算护栏；持有 Model / MemoryStore / 错误与消费端端口，零同级 internal 依赖）
  │     ├── internal/llm/          内置标准模型客户端（OpenAI / Anthropic 兼容）
  │     ├── internal/memory/       轻状态包存储（modernc.org/sqlite WAL：timeline / inbox / event_cursors / hooks / routines）
  │     └── internal/mcp/          纯双管 MCP 客户端引擎（stdio / HTTP / embedded；Tools + SEP-3415 Events）
  └── 按配置直连任意外部标准 MCP 端点（如 hbots /mcp、独立 IM MCP Server、SaaS MCP）
        │
        ▼
contract/ （仅依赖 Go 标准库的 SEP-3415 MCP 事件线协议模块，仅被 botcore/internal/mcp、telegram/、clock/ 共享）
```

各层职责与边界如下：

- **协议模块（`contract/`）**：仅定义标准库零依赖的 SEP-3415 MCP Events 线协议常量与 JSON-RPC 载荷结构体（`events/list`、`events/poll`、`events/subscribe`、`events/unsubscribe`、`notifications/events/*`），零业务接口、零内核状态、零 `hbots` 概念。
- **单 Bot 微内核（`botcore/`）**：对外**只暴露根包** `*botcore.Instance` 与极简装配/运维类型（不暴露 `WithModel`/`WithMemory`）。彻底废除按聊天窗口割裂的 `SessionID`；`internal/core` 承担微内核引擎 `Engine`，并就地定义 `Model`、`MemoryStore`、哨兵错误及消费端接口（`EmbeddedMCPServer`、`HTTPAuthInjector`），由 `secret.AuthInjector` 与各起步模块隐式满足，严格禁止 `internal/core` 导入 `internal/{llm,memory,mcp}`。
- **官方起步 MCP 组件（4 个顶层平级独立模块，互不依赖，可逐项删除或替换）**。每个模块根包只暴露 `NewService` 与 `NewServer`；领域实现在 `internal/service`，MCP 工具与 SEP-3415 在 `internal/mcp`，两边只在根包的 `providerAdapter` 汇合：
  - `telegram/`：标准 MCP + SEP-3415 Events，事件游标使用全局递增 `update.ID` 保证跨重启不丢消息；
  - `notes/`：`read(names)` 按名稳定读全文（如 `AGENTS.md`）+ `write`/`edit`/`append` 修改 + `search` 关键词召回 + `list`/`delete`（零仓库内模块依赖）；
  - `workboard/`：活跃任务真相卡片（`create` / `update` / `complete` / `list`，持久化至 `workboard.json`，零仓库内模块依赖）；
  - `clock/`：当前时间与跨天自我唤醒（`now` / `schedule` / `cancel` / `list` + 单调持久化游标的 `clock.wakeup` Event）。
- **凭据隔离模块（`secret/`）**：独立顶层模块（零仓库内模块依赖）。根包只暴露 `NewService`、`Seal` 与类型别名，实现在 `internal/service`，没有 `internal/mcp`。使用 SQLite WAL 逐条 AES-256-GCM 加密（AAD 绑定 `owner+"\x00"+name`），提供 X25519 `Seal`/`SetSealed` 信封写入与返回不透明 `*secret.AuthInjector`（隐式满足 `botcore.HTTPAuthInjector`）；自身不碰密钥文件，由宿主注入（默认 `<home>/keys/secret.{master,private}` 或环境变量 `HBOT_SECRET_MASTER_KEY` / `HBOT_SECRET_PRIVATE_KEY`）。
- **唯一装配层与宿主二进制（`hbot/`）**：内部对齐 `hbots` 分为 `localipc/`、`server/{config,bots,app,host,opsapi}`、`client/{config,ops}`（`server` 与 `client` 严禁互相引用），支持本机离线与远程 `/v1/ops/*` 双模式运维。
  - `server/app`：有状态 `*app.App` 总装配控制器，支持单 Bot 启停/重启、在线 Hook 管理与轻状态包流式导出/导入；
  - `server/bots`：`1..N` 多 Bot 调度（每 Bot `.lock` 防双开、单 Bot `Start`/`Stop`、`Statuses`）与流式轻状态包迁移；
  - `server/opsapi`：默认关闭（配置 `server.ops_addr` 开启），提供一次性内存配对码、Admin Token（仅存 SHA-256 哈希）与 X25519 密文写密钥；
  - `client/{config,ops}`：本地 `~/.hbot/client.yaml` 与远程 Ops HTTP Client（使用顶层 `secret.Seal` 封包）。

---

## 2. 核心设计原则

1. **单一主体（Single Mind）**：一个 Bot 只有一个连续运行的时间线（`timeline` + 滚动摘要 `timeline_summary`），跨渠道（Telegram、Clock、`hbots`）事件全部进入同一意识，靠 `workboard` 卡片与 `notes` 关联跨天任务与回调目标。
2. **纯双管标准 MCP（入：`Events`，出：`Tools`）**：不强依赖冷门的 MCP `Resources`。任何标准 MCP Server（含 `hbots /mcp`）均可零适配直连。
3. **Tool 即 Hook + 模型可自编排**：内核提供 `hooks` 和 `routines` 两个元能力：
   - 任何外部 MCP Tool、内核组合宏 `routine__*` 或外部 `hbots` `.star` 流水线，既可由模型思考时主动调用，也可挂载到生命周期 Hook 上以 0-Token 确定性自动运行。
4. **凭据与推理上下文物理隔离**：密钥仅在顶层 `secret/` 构造的不透明 `*secret.AuthInjector`（隐式实现 `botcore.HTTPAuthInjector`，HTTP `RoundTripper`）处注入，LLM SDK 初始化仅传占位 Key，推理上下文与日志永不见明文凭据；远程写入强制走 X25519 信封加密。
5. **零 `hbots` 耦合与可删除性测试**：`contract/`、`botcore/` 与 `hbot/` 核心包零 `hbots` 概念；删除任意起步模块（`telegram/`、`notes/`、`workboard/`、`clock/`）均不影响微内核完整性。

---

## 3. Actor 双循环、持久化 Inbox 与休眠门禁

### 3.1 双循环并排（并发收件 + 单一主脑串行推进）

```text
[左侧：事件循环（后台并发常驻，永不阻塞）]
  各 MCP 的 events/poll 长轮询 + notifications/events/* 推送拦截
        │  同一 SQLite 事务：落盘 inbox(status=unread，幂等去重) + 推进 event_cursors（触达即签收）
        ▼
  ┌──────────────────────────────────────────────────────────┐
  │ state.db :: inbox 表（极简两态：unread → read / dead）    │
  └──────────────────────────────────────────────────────────┘
        │  EventTriage 端口（默认：睡着叫醒，醒着步间 inject；可选 TriageLLM 小模型前台）
        │  输出：interrupt / inject / next_turn / passive / drop
        ▼
[右侧：单一主脑工作循环（core.Engine，同一时刻最多 1 个在跑）]
```

- **触达即签收**：事件安全落盘 `inbox` 并在同一事务推进上游 `cursor`，对上游 MCP 服务端即交接完毕。
- **显式确认（不标 `read` 不准睡）**：内核提供 `inbox__mark_read(event_ids)` 与 `inbox__list`。模型输出 0 ToolCalls 试图休眠时，内置休眠门禁检查本轮是否仍有未确认的 `unread` 事件——有则驳回休眠并提醒模型处理或转记白板/闹钟后确认；异常中止/超预算时未读事件保持 `unread` 自动重试（达到 `MaxInboxAttempts` 后转为 `dead` 防毒丸死循环）。
- **打断与诚实记账**：收到 `interrupt` 时立即取消正在进行的 LLM 调用；正在运行的 Tool 给予短宽限期（`InterruptGrace`）后取消 `ctx`，并在时间线如实记录「工具被中断，外部副作用可能已生效或未生效」。

### 3.2 内核元能力（属于 `botcore`，非外部 MCP 注入）

1. **3 个纯喂料/门禁 Hook 槽位（`hooks`）**：
   - `before_system`：醒来拼 `System` 时执行，非空结果贴在 `System` 末尾（不传入 `event.text`，最大化命中 Prompt Cache），典型挂载 `notes__read(names=["AGENTS.md"])`；
   - `before_wake`：第 1 步思考前执行，支持 `{{now}}`、`{{event.text}}`、`{{event.endpoint}}` 等安全 JSON 转义模板，典型挂载 `clock__now`、`workboard__list(active)` 或 `routine__*`；
   - `before_sleep`：模型 0 ToolCalls 试图休眠时执行；返回非空文本即**驳回休眠**并作为提示词压回时间线继续干活，全部为空才放行休眠（受 `MaxSleepRejects` 兜底）。
   - **护栏**：单 Hook 独立超时与输出截断；`before_system`/`before_wake` 失败只记警告不卡死唤醒，`before_sleep` 失败不误驳回休眠；支持 `DisableSelfMount` 禁用模型自挂载，并提供 `hbot ops hook list/delete` 人工接管。
2. **轻量声明式组合宏（`routines`）**：
   - 通过 `routines__define` 把跨端点多步 Tool 调用用 JSON 步骤清单封装为 0-Token 确定性组合工具 `routine__<name>`（支持 `{{input.*}}` / `{{steps.*}}` 引用、`on_error` 策略、递归深度上限 `4` 防套娃）。
   - 复杂分支、循环、带外密钥或人类审批流程直接交给外部 `hbots` `.star` 流水线。

---

## 4. 上下文组装与轻状态包

### 4.1 发给大模型的 3 块结构

1. **`System`**（静态稳定区）：内核极简运作协议 + 用户岗位说明书 + `before_system` Hook 输出。
2. **`Messages`**（唯一连续时间线）：`timeline_summary`（如有）+ 近期活跃 `timeline` + 本次唤醒帧（`before_wake` Hook 输出 + 本批 `unread` 事件）。`assistant` 纯文本仅作为大脑给下一步与未来自己的内部注释，不会自动外发。
3. **`Tools`**（固定字典序）：全部外部 MCP Tools + 内核元工具（`inbox__*`、`hooks__*`、`routines__*`）+ `routine__*`。单条工具返回超长按 UTF-8 字符边界安全截断。

### 4.2 轻状态包规范（`~/.hbot/bots/<bot_id>/`）

```text
~/.hbot/bots/<bot_id>/
├── manifest.json     # Bot 身份标识与 Schema 版本（v2）
├── state.db          # modernc.org/sqlite：timeline / timeline_summary / inbox / event_cursors / hooks / routines
├── memory/           # notes 起步 MCP 管理的 Markdown 文档（如 AGENTS.md 与笔记）
├── workboard.json    # workboard 起步 MCP 的任务真相卡片
└── clock.json        # clock 起步 MCP 的闹钟与单调事件游标
```

---

## 5. 依赖边界与静态守卫

| 模块 / 包 | 禁止依赖 | 约束目的 |
| --- | --- | --- |
| `contract/` | 除 Go 标准库与自身外的任何包 | 保持 SEP-3415 线协议包零依赖、零 `hbots` 概念 |
| `botcore/internal/core/` | `botcore/internal/{llm,memory,mcp}`、`contract/` | 强制 `core.Engine` 处于底层并内聚自身端口/模型/错误，零同级实现依赖 |
| `botcore/internal/{llm,memory}/` | `contract/` | 禁止模型与存储实现依赖 SEP-3415 线协议包 |
| `botcore/`（全部包） | `hbot/`、`secret/`、`telegram/`、`notes/`、`workboard/`、`clock/`、配置/CLI 库、`os.Getenv` | 保证微内核可独立嵌入、零配置耦合 |
| `secret/` | `botcore/`、`contract/`、`hbot/`、`telegram/`、`notes/`、`workboard/`、`clock/`、配置/CLI 库、`os.Getenv` | 保证凭据模块零仓库内依赖、不碰环境变量与密钥文件 |
| `secret/internal/service` | `modelcontextprotocol/go-sdk`、同模块 `internal/mcp` | 凭据实现只有 service，没有 MCP 适配层 |
| `notes/`、`workboard/` | `botcore/`、`contract/`、`hbot/`、`secret/`、彼此间互相导入、配置/CLI 库、`os.Getenv` | 无 SEP-3415 依赖，零仓库内依赖，可随时删除或迁出独立仓库 |
| `telegram/`、`clock/` | `botcore/`、`hbot/`、`secret/`、彼此间互相导入、配置/CLI 库、`os.Getenv` | 保证起步模块横向隔离（仅按需复用 `contract/` 的 SEP-3415 线协议） |
| `notes/`、`workboard/`、`clock/`、`telegram/` 的 `internal/service` | 同模块 `internal/mcp`、`modelcontextprotocol/go-sdk`；`clock`/`telegram` 的 service 另禁止 `contract` | 领域实现不认识 MCP 线协议 |
| 上述四个模块的 `internal/mcp` | 同模块 `internal/service`；`telegram/internal/mcp` 另禁止 `go-telegram` | MCP 适配只依赖 Provider，不依赖领域包 |
| `hbot/cmd/` | `botcore/`、`contract/`、`secret/`、`telegram/`、`notes/`、`workboard/`、`clock/` | 强制 `cmd/` 为薄 CLI 外壳 |
| `hbot/internal/client/` | `hbot/internal/server/`、`botcore/`、全部 4 个起步模块 | 严禁客户端反向引用服务端或内核 |
| `hbot/internal/server/` | `hbot/internal/client/` | 严禁服务端反向引用客户端 |
| `hbot/`（非 `cmd/`） | `hbot/cmd/` | 禁止业务/装配包反向导入 CLI 入口 |
