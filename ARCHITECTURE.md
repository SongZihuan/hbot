# HBot 架构设计文档

HBot 是一个由多个独立 Go 模块组成的扁平 Go workspace（`go.work`）项目，围绕**单一主体（Single Mind）**单 Bot 微内核 `botcore` 与**纯双管标准 MCP（入：`Events`，出：`Tools`）**，采用「**契约独立、核心与存储对称、纯 Go 确定性 O/T/A 主循环、起步 MCP 模块可删换、单一宿主装配、零 `hbots` 耦合**」的分层架构。

设计哲学与业务愿景见 [VISION.md](./VISION.md)，核心术语定义见 [GLOSSARY.md](./GLOSSARY.md)。

---

## 1. 总体分层与模块拓扑

```text
hbot/ （唯一宿主二进制与控制面底座：cmd/hbot + internal/{localipc, server/*, client/*}）
  ├── 装配顶层凭据模块 secret/（SQLite WAL 逐条 AES-256-GCM + AAD + X25519 信封 + AuthInjector）
  ├── 装配可替换起步 MCP 组件（顶层平级独立模块，经 net.Pipe 内嵌标准 MCP 传输，随时可删换）
  │     ├── telegram/              telegram.message.received Event + send_message Tool
  │     └── clock/                 当前时间与持久化闹钟（clock.wakeup Event）
  ├── 嵌入 botcore/（纯 Go 嵌入式单一主体微内核库，仅暴露根包与直接装配入口）
  │     ├── internal/engine/       核心域（纯 Go 确定性 O/T/A 循环、inbox、timeline、memory、todo 及共享端口/值类型/错误；仅依赖标准库）
  │     ├── internal/store/        轻状态包存储（SQLite WAL + memory/ Markdown + todo.json；实现 engine.Store / CursorReader / MemoryStore / TodoStore）
  │     ├── internal/llm/          内置标准模型客户端（OpenAI / Anthropic + WithGuard 带外护栏 + sanitizeMessages）
  │     └── internal/mcp/          纯双管 MCP 客户端引擎（stdio / HTTP / embedded；实现 engine.EventSource / engine.Toolset）
  └── 按配置直连任意外部标准 MCP 端点（如 hbots /mcp、独立 IM MCP Server、SaaS MCP）
        │
        ▼
contract/ （仅依赖 Go 标准库的 SEP-3415 MCP 事件线协议模块，仅被 botcore/internal/mcp、telegram/、clock/ 共享）
```

各层职责与边界如下：

- **协议模块（`contract/`）**：仅定义标准库零依赖的 SEP-3415 MCP Events 线协议常量与 JSON-RPC 载荷结构体（`events/list`、`events/poll`、`events/subscribe`、`events/unsubscribe`、`notifications/events/*`），零业务接口、零内核状态、零 `hbots` 概念。
- **单 Bot 微内核（`botcore/`）**：对外**只暴露根包** `*botcore.Instance` 与极简装配/运维类型。内部采用对称六边形架构：核心域 `internal/engine/`（合并纯 Go 确定性 O/T/A 事件循环、`inbox`、`timeline`、`memory` 与 `todo` 领域逻辑及内置工具集，仅依赖 Go 标准库）导出最小端口接口、值类型与哨兵错误；3 个外部适配器 `internal/{store,llm,mcp}` 单向依赖 `internal/engine`，彼此严禁横向 `import`，在根包 `botcore.go` 直接装配。
- **官方起步 MCP 组件（2 个顶层平级独立模块，互不依赖，可逐项删除或替换）**：
  - `telegram/`：标准 MCP + SEP-3415 Events，事件游标使用全局递增 `update.ID` 保证跨重启不丢消息；
  - `clock/`：当前时间与跨天自我唤醒（`now` / `schedule` / `cancel` / `list` + 单调持久化游标的 `clock.wakeup` Event）。
- **凭据隔离模块（`secret/`）**：独立顶层模块（零仓库内模块依赖），使用 SQLite WAL 逐条 AES-256-GCM 加密（AAD 绑定 `owner+"\x00"+name`），提供 X25519 `Seal`/`SetSealed` 信封写入与返回不透明 `*secret.AuthInjector`（隐式满足 `botcore.HTTPAuthInjector`）。
- **唯一装配层与宿主二进制（`hbot/`）**：内部对齐 `hbots` 分为 `localipc/`、`server/{config,bots,app,host,opsapi}`、`client/{config,ops}`（`server` 与 `client` 严禁互相引用），支持本机离线与远程 `/v1/ops/*` 双模式运维。

---

## 2. 核心设计原则

1. **单一主体（Single Mind）**：一个 Bot 只有一个连续运行的时间线（`timeline` + 滚动摘要 `timeline_summary`），跨渠道（Telegram、Clock、`hbots`）事件全部进入同一意识，靠内核一等 `todo` 卡片与 `memory` 文档维持长期记忆与跨天任务。
2. **心跳锁死在 Go 内核**：`inbox`、`timeline`、`memory`、`todo` 四个内在能力对称收编于 `engine/`（领域与内置工具）与 `store/`（持久化实现），彻底消除外部脚本编排带来的自我变砖风险；宿主可通过 `WithMemoryStore` / `WithTodoStore` 替换存储实现。
3. **纯双管标准 MCP（入：`Events`，出：`Tools`）**：外部世界（Telegram、Clock、`hbots /mcp`、SaaS）统一走标准 MCP 接入，不预设其存在。
4. **凭据与推理上下文物理隔离**：密钥仅在顶层 `secret/` 构造的不透明 `*secret.AuthInjector` 处注入，推理上下文与日志永不见明文凭据；远程写入强制走 X25519 信封加密。
5. **零 `hbots` 耦合**：`contract/`、`botcore/` 与 `hbot/` 核心包零 `hbots` 概念；删除任意起步 MCP 模块（`telegram/`、`clock/`）均不影响微内核完整性。

---

## 3. 单协程 Harness 与 O/T/A 协程

```text
  [ O 协程：MCP 事件采集 ]  ──(EventExternal)───────────────────┐
  [ T 协程：llm.Model 推理 ] ──(EventThinkDone / Failed)────────┼──▶ [ Engine 单协程主循环 ]
  [ A 协程：工具/元工具执行 ] ──(EventActionDone / Failed)───────┤      ├─ 持有唯一状态：unread / pendingObs / tracker
  [ 超时巡检 / 自举 kick ]   ──(EventInternal)──────────────────┘      ├─ 纯 Go 确定性状态机处理 6 类事件
                                                                       └─ 自动注入 memory / todo 快照并派生 T/A
```

- **触达即签收**：外部观察进入主循环后，在同一 SQLite 事务内幂等写入 `inbox(status=unread)` 并推进上游 `cursor`。
- **零锁状态与过期过滤**：`unread`、`pendingObs`、`gateRejects` 与 `taskTracker` 仅在单协程主循环内读写。O/T/A 协程完全无状态，只通过只写 `EventSink` 回传事件；每次 `think` 分配递增 `ThinkID`，过期结果自动丢弃；`action_timeout` 到期时立即取消并合成失败结果，防止挂死工具阻塞汇聚屏障。
- **休眠门禁**：`EventThinkDone` 无工具调用但仍有 `unread_ids` 时，内核自动注入 `[sleep gate]` 提示并拉回思考（连续驳回达 2 次后放行）；模型通过 `inbox__mark_read` 确认后清理未读。

---

## 4. 上下文组装与轻状态包

### 4.1 发给大模型的 3 块结构

1. **`System`**（稳定区 + 实时内核快照）：内核极简运作协议 + 宿主角色提示 + `[Memory]`（置顶 `AGENTS.md` 与记忆文件索引）+ `[Active Todos]`（活跃任务卡片摘要）。快照仅附带在当次请求中，不重复落盘污染 `timeline`。
2. **`Messages`**（唯一连续时间线）：`timeline_summary`（如有）+ 近期活跃 `timeline` + 尚未落盘的 `pendingObs` 观察帧（发出前经 `llm` 层 `sanitizeMessages` 修复邻接）。
3. **`Tools`**（固定字典序）：全部外部 MCP Tools + 内置 `inbox__*`、`memory__*`、`todo__*` 工具。单条工具返回超长按 UTF-8 字符边界安全截断。

### 4.2 轻状态包规范（`~/.hbot/bots/<bot_id>/`）

```text
~/.hbot/bots/<bot_id>/
├── manifest.json     # Bot 身份标识与 Schema 版本（v3）
├── state.db          # modernc.org/sqlite：timeline / timeline_summary / inbox / event_cursors
├── memory/           # store 管理的 Markdown 长期记忆文档（如 AGENTS.md）
├── todo.json         # store 管理的待办任务卡片
└── clock.json        # clock 起步 MCP 的闹钟与单调事件游标
```

---

## 5. 依赖边界

| 模块 / 包 | 禁止依赖 | 约束目的 |
| --- | --- | --- |
| `contract/` | 除 Go 标准库与自身外的任何包 | 保持 SEP-3415 线协议包零依赖、零 `hbots` 概念 |
| `botcore/internal/engine/` | `botcore/internal/{store,llm,mcp}`、`contract/` | 强制核心域仅依赖 Go 标准库，零外部适配器依赖 |
| `botcore/internal/store/` | `botcore/internal/{llm,mcp}`、`contract/` | 允许向内依赖 `internal/engine`，禁止适配器横向依赖 |
| `botcore/internal/llm/` | `botcore/internal/{store,mcp}`、`contract/` | 允许向内依赖 `internal/engine`，禁止适配器横向依赖 |
| `botcore/internal/mcp/` | `botcore/internal/{store,llm}` | 允许向内依赖 `internal/engine` 与 SEP-3415 线协议包 `contract/` |
| `botcore/`（全部包） | `hbot/`、`secret/`、`telegram/`、`clock/`、配置/CLI 库、`os.Getenv` | 保证微内核可独立嵌入、零配置耦合 |
| `secret/` | `botcore/`、`contract/`、`hbot/`、`telegram/`、`clock/`、配置/CLI 库、`os.Getenv` | 保证凭据模块零仓库内依赖、不碰环境变量与密钥文件 |
| `telegram/`、`clock/` | `botcore/`、`hbot/`、`secret/`、彼此间互相导入、配置/CLI 库、`os.Getenv` | 保证起步模块横向隔离（仅按需复用 `contract/`） |
| `hbot/cmd/` | `botcore/`、`contract/`、`secret/`、`telegram/`、`clock/` | 强制 `cmd/` 为薄 CLI 外壳 |
| `hbot/internal/client/` | `hbot/internal/server/`、`botcore/`、起步模块 | 严禁客户端反向引用服务端或内核 |
| `hbot/internal/server/` | `hbot/internal/client/` | 严禁服务端反向引用客户端 |
