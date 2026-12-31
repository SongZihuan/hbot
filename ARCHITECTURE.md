# HBot 架构设计文档

HBot 是一个由多个独立 Go 模块组成的扁平 Go workspace（`go.work`）项目，围绕**单一主体（Single Mind）**单 Bot 微内核 `botcore` 与**纯双管标准 MCP（入：`Events`，出：`Tools`）**，采用「**契约独立、核心与存储对称、纯 Go 同步常驻主循环、统一持久化待办队列、起步 MCP 模块可删换、单一宿主装配、零 `hbots` 耦合**」的分层架构。

设计哲学与业务愿景见 [VISION.md](./VISION.md)，核心术语定义见 [GLOSSARY.md](./GLOSSARY.md)。

---

## 1. 总体分层与模块拓扑

```text
hbot/ （唯一宿主二进制与控制面底座：cmd/hbot + internal/{localipc, server/*, client/*}）
  ├── 装配顶层凭据模块 secret/（SQLite WAL 逐条 AES-256-GCM + AAD + X25519 信封 + AuthInjector）
  ├── 装配可替换起步 MCP 组件（顶层平级独立模块，经 net.Pipe 内嵌标准 MCP 传输，随时可删换）
  │     ├── telegram/              telegram.message.received Event + send_message Tool
  │     └── irc/                   message Event + send_message Tool
  ├── 嵌入 botcore/（纯 Go 嵌入式单一主体微内核库，仅暴露根包与直接装配入口）
  │     ├── internal/engine/       核心域（纯 Go 同步常驻主循环、统一待办队列、cron、timeline、memory 及共享端口/值类型/错误；仅依赖标准库）
  │     ├── internal/store/        轻状态包存储（SQLite WAL + memory/ Markdown；实现 engine.TimelineStore / TodoStore / JobStore / CronStore / CursorReader / MemoryStore）
  │     ├── internal/llm/          内置标准模型客户端（OpenAI / Anthropic + WithGuard 带外护栏 + sanitizeMessages）
  │     └── internal/mcp/          纯双管 MCP 客户端引擎（stdio / HTTP / embedded；实现 engine.EventSource / engine.Toolset）
  └── 按配置直连任意外部标准 MCP 端点（如 hbots /mcp、独立 IM MCP Server、SaaS MCP）
        │
        ▼
contract/ （仅依赖 Go 标准库的 SEP-3415 MCP 事件线协议模块，仅被 botcore/internal/mcp、telegram/ 与 irc/ 共享）
```

各层职责与边界如下：

- **协议模块（`contract/`）**：仅定义标准库零依赖的 SEP-3415 MCP Events 线协议常量与 JSON-RPC 载荷结构体（`events/list`、`events/poll`、`events/subscribe`、`events/unsubscribe`、`notifications/events/*`），零业务接口、零内核状态、零 `hbots` 概念。
- **单 Bot 微内核（`botcore/`）**：对外**只暴露根包** `*botcore.Instance` 与极简装配/运维类型。内部采用对称六边形架构：核心域 `internal/engine/`（合并纯 Go 同步常驻主循环、统一待办队列、定时唤醒 `cron`、`timeline` 与 `memory` 领域逻辑及内置工具集，仅依赖 Go 标准库）导出最小端口接口、值类型与哨兵错误；3 个外部适配器 `internal/{store,llm,mcp}` 单向依赖 `internal/engine`，彼此严禁横向 `import`，在根包 `botcore.go` 直接装配。
- **官方起步 MCP 组件（顶层平级独立模块，可删除或替换）**：
  - `telegram/`：标准 MCP + SEP-3415 Events，事件游标使用全局递增 `update.ID` 保证跨重启不丢消息。
  - `irc/`：标准 MCP + SEP-3415 Events，作为客户端连接单独部署的 IRC 服务器；hbot 不拉起该服务器。
- **凭据隔离模块（`secret/`）**：独立顶层模块（零仓库内模块依赖），使用 SQLite WAL 逐条 AES-256-GCM 加密（AAD 绑定 `owner+"\x00"+name`），提供 X25519 `Seal`/`SetSealed` 信封写入与返回不透明 `*secret.AuthInjector`（隐式满足 `botcore.HTTPAuthInjector`）。
- **唯一装配层与宿主二进制（`hbot/`）**：内部对齐 `hbots` 分为 `localipc/`、`server/{config,bots,app,host,opsapi}`、`client/{config,ops}`（`server` 与 `client` 严禁互相引用），支持本机离线与远程 `/v1/ops/*` 双模式运维。

---

## 2. 核心设计原则

1. **单一主体（Single Mind）**：一个 Bot 只有一个连续运行的时间线（`timeline` + 滚动摘要 `timeline_summary`），跨渠道（Telegram、内置 `cron`、`hbots`）事件全部进入同一意识，靠统一持久化待办队列（`todos`）、定时唤醒表（`cron_jobs`）与 `memory` 文档维持长期记忆与跨天任务。
2. **心跳锁死在 Go 内核**：统一待办队列、定时唤醒（`cron`）、`timeline`、`memory` 四个内在能力对称收编于 `engine/`（领域与内置工具）与 `store/`（持久化实现），彻底消除外部脚本编排带来的自我变砖风险；宿主可通过 `WithMemoryStore` / `WithTodoStore` 替换存储实现。
3. **纯双管标准 MCP（入：`Events`，出：`Tools`）**：外部世界（Telegram、`hbots /mcp`、SaaS）统一走标准 MCP 接入，不预设其存在。
4. **凭据与推理上下文物理隔离**：密钥仅在顶层 `secret/` 构造的不透明 `*secret.AuthInjector` 处注入，推理上下文与日志永不见明文凭据；远程写入强制走 X25519 信封加密。
5. **零 `hbots` 耦合**：`contract/`、`botcore/` 与 `hbot/` 核心包零 `hbots` 概念；删除起步 MCP 模块（`telegram/`）不影响微内核完整性。

---

## 3. 同步常驻主循环与统一待办队列

```text
  [ 后台 EventSource 协程 ] ──(先写入持久化 todos + 推进 cursor)──▶ [ wakeCh (cap=1) 非阻塞通知 ]
                                                                                  │
                                                                                  ▼
                                                                   [ Engine 同步常驻主循环 ]
                                                                     ├─ 队列空：阻塞等待 wakeCh / ctx.Done()
                                                                     └─ 队列非空：Build -> Model -> Persist -> 串行执行工具
```

- **统一待办队列**：合并原 `inbox` 与 `todo` 为单一 SQLite `todos` 表（schema v4），只保留 `pending` 事项驱动主循环。首次打开旧目录时，会在单事务内把旧 `inbox` 表与 `todo.json` / `workboard.json` 幂等迁入 `todos`。
- **触达即签收**：后台事件源进入 `ObservationSink` 后，在同一 SQLite 事务内按 `(source, event_id)` 幂等写入 `todos(status=pending)` 并推进上游 `cursor`，再向容量为 1 的 `wakeCh` 非阻塞发信号。
- **零轮询与防丢唤醒**：主循环固定按 `drainWake -> listPending -> 为空时 waitWake` 顺序运行；启动时恢复全部持久化 `pending` 待办，加载失败直接返回错误。
- **两个出路与未处理提醒**：每条待办只有两个出路——处理完并清掉（`todo__complete` / `todo__abandon`），或者由模型自己挂 `cron` 延后并清掉当前待办（`todo__defer` 或 `cron__schedule` 配合清掉待办）。读取不自动移出，每轮结束时引擎检查本轮被唤醒的待办：既未清掉也未挂 `cron` 延后的待办保留在队列中（不扣留、不丢弃），下一轮唤醒时在上下文末尾明确提醒模型「这条待办尚未处理，请清掉或挂 cron 延后」。不存在唤醒次数上限、死信队列或待办退避，空转由 LLM 层现有的临时限流（`WithGuard`）兜底。同一步内的工具调用按序串行执行；助手消息时间线落盘失败时不执行工具。
- **引擎内定时唤醒（`cron`）**：
  - `cron` 是真正的延后待办机制，保存所有以后再做的事与兜底追问，每条均带触发时间并持久化在 SQLite `cron_jobs` 表（schema v6）。模型通过 `cron__schedule` / `cron__cancel` / `cron__list` / `cron__now`（均仅允许前台 `bg=0`）或 `todo__defer` 自行安排定时；引擎不替模型自动延后或退避。
  - 后台定时协程零忙轮询：无待触发条目时阻塞等待变更通知，有条目时精确等待最早触发时刻（固定宽度 UTC 文本存储避免字典序错乱）。到点后在单事务内将条目标记为 `fired` 并以 `(source='cron', event_id='cron-<seq>-<id>')` 幂等写入 `todos`（每条定时到点只产生一条待办），再通过 `wakeCh` 唤醒主循环；前台工具执行期间到点同样按突发思考规则触发 `urgentCh`。
  - `todo__defer` 使用确定性 ID `defer-todo-<todoID>` 并绑定 `todo_id`：标记 `deferred` 失败时会撤回刚刚安排的定时；已有待办在 `todo__complete` / `todo__abandon` 时会自动清理绑定到该待办的未触发定时，不影响模型独立调度的定时条目。
  - 旧版 `clock.json` 自动迁移：首次升级到 schema v6 时，单事务内将未触发闹钟（含 `defer-todo-*` 的 `todo_id` 提取）迁入 `cron_jobs`，并将 `event_cursors('clock', 'clock.wakeup')` 之后的未消费已触发事件幂等迁入 `todos`（同时推进游标防重），原 `clock.json` 文件保留作备份。
- **任务前后台超时与后台任务管理**：
  - 每个工具调用都有前台超时与后台超时（均支持注册默认值/上限与模型在上限内覆盖，`foreground_timeout` / `background_timeout` 由引擎在调用前校验并剥离）。`fg=0` 直接转后台；`bg=0` 禁止转后台；`bg=-1` 后台不限时；禁止 `fg<0`、`fg=0 && bg=0` 与其他非法负数。后台超时从转入后台时刻开始计算。
  - 兼容默认值：未显式声明 `ToolSpec.Timeout` 的外部/MCP 工具继续以 `ActionTimeout`（默认 2 分钟）作为前台默认与上限，后台默认 10 分钟、上限 30 分钟（不小于前台超时）；内置 `memory__*`、`todo__*`、`job__*`、`cron__*` 默认仅允许前台执行（`bg=0`）。
  - 转后台与并发上限：超过前台超时后任务继续运行，引擎立即返回含 `job_id`、`status=running` 及通知说明的回执，不取消任务；只有已转后台的任务并行。并发上限 `MaxBackgroundJobs` 默认 8，超过上限时直接报错（`fg=0` 不启动任务；`fg>0` 前台超时尝试转后台时取消并注明「副作用不确定」）。
  - 终态原子入队、取消与重启恢复：后台任务表 `background_jobs` 持久化在 SQLite `state.db`（schema v5）。完成、失败、超时在单事务内更新任务状态并写入 `todos`（`(source='job', event_id=job_id)` 幂等去重）后唤醒 `wakeCh`；提供 `job__status` 与 `job__cancel`（取消不等待工作协程退出，明确写「副作用不确定」）。进程退出时不等待工具协程，仅等待在途存储事务；进程重启时原子把残留 `running` 任务标记为 `interrupted` 并写入注明「副作用不确定」的中断待办事件，二次重启不重复产生。
- **突发思考（转后台与取消）**：
  - 第一版触发规则：前台有工具正在执行时，任意**新**事件成功写入 `todos`（外部事件、定时事件、后台任务完成/失败/超时等所有来源，`newly == true`）都会通过独立广播通道 `urgentCh` 触发突发思考，不消费 `wakeCh`。前台工具开始前已存在的待办、重复事件与前台空闲时入队的事件均不触发突发流程；本期不做紧急程度分级、冷却时间或新增配置。
  - 可转后台工具（`bg != 0`）：立即复用后台任务机制转入后台，不取消原协程，立即返回含 `job_id` 与 `status=running` 的回执，后台超时从转入后台时刻开始计算，完成后结果照常入队并唤醒主循环。若达到并发上限 `MaxBackgroundJobs` 或持久化失败无法转后台，引擎不等待协程退出，立即发送取消信号并返回标注「副作用不确定」的错误结果。
  - 不能转后台工具（`bg == 0`）：引擎只发送取消信号，不等待协程退出，立即返回标注「副作用不确定」的错误结果，不响应取消的工具也不会卡住主循环；被取消工具之后迟到的返回被丢弃，不重复写入时间线也不影响后续工具。工具约定：不能转后台且有副作用的工具必须自行保证幂等（例如使用去重 ID）。
  - 竞态与同一步配对：若工具在突发触发或前台超时瞬间已先完成，优先保留真实完成结果，不丢失不重复。同一步内若还有尚未执行的工具调用，引擎不再执行它们，而是按 `tool_call_id` 顺序写入「尚未执行已跳过、未产生副作用」的配对错误结果后立即结束本步，让模型立刻处理新事件；时间线持久化失败时仍不执行任何工具。

---

## 4. 上下文组装与轻状态包

### 4.1 发给大模型的 3 块结构

1. **`System`**（稳定区 + 实时内核快照）：内核极简运作协议 + 宿主角色提示 + `[Memory]`（置顶 `AGENTS.md` 与记忆文件索引）。
2. **`Messages`**（唯一连续时间线 + 临时待办视图）：`timeline_summary`（如有）+ 近期活跃 `timeline` + 当前 `pending` 待办临时视图（仅附带在当次请求末尾，不重复落盘污染 `timeline`；发出前经 `llm` 层 `sanitizeMessages` 修复邻接）。
3. **`Tools`**（固定字典序）：全部外部 MCP Tools + 内置 `memory__*`、`todo__*`、`job__*`、`cron__*` 工具（均附带允许范围内的 `foreground_timeout` / `background_timeout` 覆盖参数说明）。单条工具返回超长按 UTF-8 字符边界安全截断。

### 4.2 轻状态包规范（`~/.hbot/bots/<bot_id>/`）

```text
~/.hbot/bots/<bot_id>/
├── manifest.json     # Bot 身份标识与 Schema 版本（v6）
├── state.db          # modernc.org/sqlite：timeline / timeline_summary / todos / background_jobs / cron_jobs / event_cursors
├── events/           # 按天切分的结构化运行事件 JSONL，与 state.db 分开
└── memory/           # store 管理的 Markdown 长期记忆文档（如 AGENTS.md）
```

> 注：旧版目录若仍包含 `clock.json` / `todo.json` / `workboard.json`，首次打开时会自动迁移进 `state.db` 并保留原文件作备份；轻状态包导出/导入仍保留这些文件名以兼容旧包迁移。

---

## 5. 依赖边界

| 模块 / 包 | 禁止依赖 | 约束目的 |
| --- | --- | --- |
| `contract/` | 除 Go 标准库与自身外的任何包 | 保持 SEP-3415 线协议包零依赖、零 `hbots` 概念 |
| `botcore/internal/engine/` | `botcore/internal/{store,llm,mcp}`、`contract/` | 强制核心域仅依赖 Go 标准库，零外部适配器依赖 |
| `botcore/internal/store/` | `botcore/internal/{llm,mcp}`、`contract/` | 允许向内依赖 `internal/engine`，禁止适配器横向依赖 |
| `botcore/internal/llm/` | `botcore/internal/{store,mcp}`、`contract/` | 允许向内依赖 `internal/engine`，禁止适配器横向依赖 |
| `botcore/internal/mcp/` | `botcore/internal/{store,llm}` | 允许向内依赖 `internal/engine` 与 SEP-3415 线协议包 `contract/` |
| `botcore/`（全部包） | `hbot/`、`secret/`、`telegram/`、`irc/`、配置/CLI 库、`os.Getenv` | 保证微内核可独立嵌入、零配置耦合 |
| `secret/` | `botcore/`、`contract/`、`hbot/`、`telegram/`、`irc/`、配置/CLI 库、`os.Getenv` | 保证凭据模块零仓库内依赖、不碰环境变量与密钥文件 |
| `telegram/` | `botcore/`、`hbot/`、`secret/`、配置/CLI 库、`os.Getenv` | 保证起步模块横向隔离（仅按需复用 `contract/`） |
| `irc/` | `botcore/`、`hbot/`、`secret/`、`telegram/`、配置/CLI 库、`os.Getenv` | 保证 IRC 开发通道横向隔离（仅按需复用 `contract/`） |
| `hbot/cmd/` | `botcore/`、`contract/`、`secret/`、`telegram/`、`irc/` | 强制 `cmd/` 为薄 CLI 外壳 |
| `hbot/internal/client/` | `hbot/internal/server/`、`botcore/`、起步模块 | 严禁客户端反向引用服务端或内核 |
| `hbot/internal/server/` | `hbot/internal/client/` | 严禁服务端反向引用客户端 |
