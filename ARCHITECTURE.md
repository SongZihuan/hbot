# HBot 架构设计文档

HBot 是一个由多个独立 Go 模块组成的扁平 Go workspace（`go.work`）项目，围绕**单一主体（Single Mind）**单 Bot 微内核 `botcore` 与**纯双管标准 MCP（入：`Events`，出：`Tools`）**，采用「**契约独立、子包零横向依赖、单协程 Harness 编排、Starlark 可编程策略、起步模块可删除替换、单一宿主装配、零 `hbots` 耦合**」的分层架构。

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
  ├── 嵌入 botcore/（纯 Go 嵌入式单一主体微内核库，仅暴露根包与直接装配入口）
  │     ├── internal/engine/       核心域（单协程事件循环、O/T/A 调度、收件箱、时间线及共享端口/值类型/错误；仅依赖标准库）
  │     ├── internal/star/         Starlark 确定性编排沙箱与 harness__*_program 工具集（实现 engine.Program / engine.Toolset）
  │     ├── internal/llm/          内置标准模型客户端（OpenAI / Anthropic + WithGuard 带外护栏 + sanitizeMessages；实现 engine.Model）
  │     ├── internal/mcp/          纯双管 MCP 客户端引擎（stdio / HTTP / embedded；实现 engine.EventSource / engine.Toolset）
  │     └── internal/state/        轻状态包存储（modernc.org/sqlite WAL v3；实现 engine.Store / CursorReader / ProgramStore）
  └── 按配置直连任意外部标准 MCP 端点（如 hbots /mcp、独立 IM MCP Server、SaaS MCP）
        │
        ▼
contract/ （仅依赖 Go 标准库的 SEP-3415 MCP 事件线协议模块，仅被 botcore/internal/mcp、telegram/、clock/ 共享）
```

各层职责与边界如下：

- **协议模块（`contract/`）**：仅定义标准库零依赖的 SEP-3415 MCP Events 线协议常量与 JSON-RPC 载荷结构体（`events/list`、`events/poll`、`events/subscribe`、`events/unsubscribe`、`notifications/events/*`），零业务接口、零内核状态、零 `hbots` 概念。
- **单 Bot 微内核（`botcore/`）**：对外**只暴露根包** `*botcore.Instance` 与极简装配/运维类型。内部采用标准六边形架构：核心域 `internal/engine/`（合并事件循环、O/T/A 调度、收件箱与时间线，仅依赖 Go 标准库）导出最小端口接口、值类型与哨兵错误；4 个外部适配器 `internal/{state,llm,mcp,star}` 单向依赖 `internal/engine`，彼此严禁横向 `import`，在根包 `botcore.go` 直接装配，无需适配器胶水层。
- **官方起步 MCP 组件（4 个顶层平级独立模块，互不依赖，可逐项删除或替换）**。每个模块根包只暴露 `NewService` 与 `NewServer`；领域实现在 `internal/service`，MCP 工具与 SEP-3415 在 `internal/mcp`，两边只在根包的 `providerAdapter` 汇合：
  - `telegram/`：标准 MCP + SEP-3415 Events，事件游标使用全局递增 `update.ID` 保证跨重启不丢消息；
  - `notes/`：`read(names)` 按名稳定读全文（如 `AGENTS.md`）+ `write`/`edit`/`append` 修改 + `search` 关键词召回 + `list`/`delete`（零仓库内模块依赖）；
  - `workboard/`：活跃任务真相卡片（`create` / `update` / `complete` / `list`，持久化至 `workboard.json`，零仓库内模块依赖）；
  - `clock/`：当前时间与跨天自我唤醒（`now` / `schedule` / `cancel` / `list` + 单调持久化游标的 `clock.wakeup` Event）。
- **凭据隔离模块（`secret/`）**：独立顶层模块（零仓库内模块依赖）。根包只暴露 `NewService`、`Seal` 与类型别名，实现在 `internal/service`，没有 `internal/mcp`。使用 SQLite WAL 逐条 AES-256-GCM 加密（AAD 绑定 `owner+"\x00"+name`），提供 X25519 `Seal`/`SetSealed` 信封写入与返回不透明 `*secret.AuthInjector`（隐式满足 `botcore.HTTPAuthInjector`）；自身不碰密钥文件，由宿主注入（默认 `<home>/keys/secret.{master,private}` 或环境变量 `HBOT_SECRET_MASTER_KEY` / `HBOT_SECRET_PRIVATE_KEY`）。
- **唯一装配层与宿主二进制（`hbot/`）**：内部对齐 `hbots` 分为 `localipc/`、`server/{config,bots,app,host,opsapi}`、`client/{config,ops}`（`server` 与 `client` 严禁互相引用），支持本机离线与远程 `/v1/ops/*` 双模式运维。
  - `server/app`：有状态 `*app.App` 总装配控制器，支持单 Bot 启停/重启与轻状态包流式导出/导入；
  - `server/bots`：`1..N` 多 Bot 调度（每 Bot `.lock` 防双开、单 Bot `Start`/`Stop`、`Statuses`）与流式轻状态包迁移；
  - `server/opsapi`：默认关闭（配置 `server.ops_addr` 开启），提供一次性内存配对码、Admin Token（仅存 SHA-256 哈希）与 X25519 密文写密钥；
  - `client/{config,ops}`：本地 `~/.hbot/client.yaml` 与远程 Ops HTTP Client（使用顶层 `secret.Seal` 封包）。

---

## 2. 核心设计原则

1. **单一主体（Single Mind）**：一个 Bot 只有一个连续运行的时间线（`timeline` + 滚动摘要 `timeline_summary`），跨渠道（Telegram、Clock、`hbots`）事件全部进入同一意识，靠 `workboard` 卡片与 `notes` 关联跨天任务与回调目标。
2. **纯双管标准 MCP（入：`Events`，出：`Tools`）**：不强依赖冷门的 MCP `Resources`。任何标准 MCP Server（含 `hbots /mcp`）均可零适配直连。
3. **Starlark 可编程编排**：内核把所有外部观察、思考完成/失败、动作完成/失败与内部定时统一归约为 `Event`，交由限步且全局冻结的 `star` 沙箱函数 `on_event(state, event)` 产出结构化指令（`think`、`cancel_think`、`act`、`cancel_action`、`ack`、`note`、`emit`、`compact`），替代旧的 3 槽位 `hooks`、JSON `routines` 与 `EventTriage`。
4. **凭据与推理上下文物理隔离**：密钥仅在顶层 `secret/` 构造的不透明 `*secret.AuthInjector`（隐式实现 `botcore.HTTPAuthInjector`，HTTP `RoundTripper`）处注入，LLM SDK 初始化仅传占位 Key，推理上下文与日志永不见明文凭据；远程写入强制走 X25519 信封加密。
5. **零 `hbots` 耦合与可删除性测试**：`contract/`、`botcore/` 与 `hbot/` 核心包零 `hbots` 概念；删除任意起步模块（`telegram/`、`notes/`、`workboard/`、`clock/`）均不影响微内核完整性。

---

## 3. 单协程 Harness、O/T/A 协程与 Starlark 编排

### 3.1 星型事件流（单协程状态归约 + 三类无状态协程）

```text
  [ O 协程：MCP 事件采集 ]  ──(EventExternal)───────────────────┐
  [ T 协程：llm.Model 推理 ] ──(EventThinkDone / Failed)────────┼──▶ [ Harness 单协程主循环 ]
  [ A 协程：工具/元工具执行 ] ──(EventActionDone / Failed)───────┤      ├─ 持有唯一状态：unread / pendingObs / tracker
  [ 超时巡检 / 自举 kick ]   ──(EventInternal)──────────────────┘      ├─ 调用 star Policy：on_event(state, event)
                                                                       └─ 执行指令：派生/取消 T、A、note、ack、compact
```

- **触达即签收**：外部观察进入 `Harness` 主循环后，在同一 SQLite 事务内幂等写入 `inbox(status=unread)` 并推进上游 `cursor`。
- **零锁状态与过期过滤**：`unread`、`pendingObs`、`gateRejects` 与 `taskTracker` 仅在 `Harness` 单协程内读写。O/T/A 协程完全无状态，只通过 `eventCh` 回传事件；每次 `think` 分配递增 `ThinkID`，取消或抢占后迟到的旧结果自动丢弃；`action_timeout` 到期时立即取消并合成失败结果，避免挂死工具阻塞屏障。
- **单一入口驱动**：所有外部事件统一经 MCP `EventSource` 通道流入 `Engine.Run` 单协程主循环，不提供旁路注入接口；`*botcore.Instance` 对外仅暴露 `Start`、`Run`、`Close` 三个生命周期方法。
- **显式确认与休眠门禁**：默认 Starlark 脚本（`star.DefaultSource`）在 `think_done` 无工具调用但仍有 `unread_ids` 时注入 `[sleep gate]` 提示并再次触发思考（连续驳回达 2 次后放行）；模型通过 `inbox__mark_read` 确认后，已确认 ID 经 `Event.AckedIDs` 带回主循环统一清理。

### 3.2 内核元工具与带外模型护栏

1. **内置 Harness 元工具**（`internal/harness/meta.go`，不依赖外部 MCP）：
   - `inbox__mark_read` / `inbox__list`：显式确认或查询收件箱事件；
   - `harness__get_program` / `harness__set_program`：读取、无副作用校验并热替换 Starlark 编排程序，持久化到 `programs` 表（受 `DisableSelfMount` 控制）。
2. **模型层带外护栏与协议修复**（`internal/llm/guard.go`）：
   - `WithGuard` 在 `llm.Model` 外层统一执行调用次数窗口限制、Token 窗口预算与瞬时错误退避重试，不再侵入主循环；
   - `sanitizeMessages` 在各线协议适配器发出请求前修复 `assistant(tool_calls)` 与 `tool_result` 的邻接关系（丢弃孤立 `tool` 消息、缺失补中断占位）。

---

## 4. 上下文组装与轻状态包

### 4.1 发给大模型的 3 块结构

1. **`System`**（静态稳定区）：内核极简运作协议 + 用户岗位说明书。
2. **`Messages`**（唯一连续时间线）：`timeline_summary`（如有）+ 近期活跃 `timeline` + 尚未落盘的 `pendingObs` 观察帧（待 `EventThinkDone` 成功后落盘，发出前经 `llm` 层 `sanitizeMessages` 修复邻接）。
3. **`Tools`**（固定字典序）：全部外部 MCP Tools + Harness 内置元工具（`inbox__mark_read`、`inbox__list`、`harness__get_program`、`harness__set_program`）。单条工具返回超长按 UTF-8 字符边界安全截断。

### 4.2 轻状态包规范（`~/.hbot/bots/<bot_id>/`）

```text
~/.hbot/bots/<bot_id>/
├── manifest.json     # Bot 身份标识与 Schema 版本（v3）
├── state.db          # modernc.org/sqlite：timeline / timeline_summary / inbox / event_cursors / programs
├── memory/           # notes 起步 MCP 管理的 Markdown 文档（如 AGENTS.md 与笔记）
├── workboard.json    # workboard 起步 MCP 的任务真相卡片
└── clock.json        # clock 起步 MCP 的闹钟与单调事件游标
```

---

## 5. 依赖边界与静态守卫

| 模块 / 包 | 禁止依赖 | 约束目的 |
| --- | --- | --- |
| `contract/` | 除 Go 标准库与自身外的任何包 | 保持 SEP-3415 线协议包零依赖、零 `hbots` 概念 |
| `botcore/internal/engine/` | `botcore/internal/{state,llm,mcp,star}`、`contract/` | 强制核心域仅依赖 Go 标准库，零外部适配器依赖 |
| `botcore/internal/state/` | `botcore/internal/{llm,mcp,star}`、`contract/` | 允许向内依赖 `internal/engine`，禁止适配器横向依赖 |
| `botcore/internal/llm/` | `botcore/internal/{state,mcp,star}`、`contract/` | 允许向内依赖 `internal/engine`，禁止适配器横向依赖 |
| `botcore/internal/mcp/` | `botcore/internal/{state,llm,star}` | 允许向内依赖 `internal/engine` 与 SEP-3415 线协议包 `contract/` |
| `botcore/internal/star/` | `botcore/internal/{state,llm,mcp}`、`contract/` | 允许向内依赖 `internal/engine`，禁止适配器横向依赖 |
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
