# HBot 架构设计文档

HBot 是一个由多个独立 Go 模块组成的扁平 Go workspace（`go.work`）项目，围绕自包含的单 Bot 微内核 `botcore` 与一等公民标准 MCP 协议，采用「**契约独立、内核极简自包含、起步模块平级隔离、单一宿主装配、零 `hbots` 耦合**」的分层架构。

设计哲学与业务愿景见 [VISION.md](./VISION.md)，核心术语定义见 [GLOSSARY.md](./GLOSSARY.md)。

> 当前状态：Phase 1 架构设计定稿，以下模块与目录为代码实现的目标拓扑规范。

---

## 1. 总体分层与模块拓扑

```text
hbot/ （唯一宿主二进制与控制面底座：CLI / 生命周期 / 凭据隔离 / 轻状态包迁移）
  ├── 装配可选起步平级模块（通过 contract 内嵌标准 MCP 传输）
  │     └── telegram/   官方起步模块：标准 MCP + io.modelcontextprotocol/events（可内嵌亦可独立运行）
  ├── 嵌入 botcore/（纯 Go 嵌入式单 Bot 微内核库，仅暴露根包）
  │     ├── internal/core/     领域模型、预算、事件与能力注册表（底层零同级 internal 依赖）
  │     ├── internal/loop/     LLM + Harness 推理循环、上下文管理与休眠唤醒推进
  │     ├── internal/llm/      内置标准模型客户端（OpenAI / Anthropic 兼容 HTTP+SSE，可替换）
  │     ├── internal/memory/   轻状态包存储（modernc.org/sqlite + Markdown + Checkpoint + Cursor）
  │     └── internal/mcp/      一等公民 MCP 客户端引擎（Core + subscriptions/listen + events + tasks）
  └── 按配置直连任意外部标准 MCP 端点（如 hbots /mcp、独立 IM MCP Server、SaaS MCP）
        │
        ▼
contract/ （零业务依赖、零 hbots 概念的极简契约模块）
```

各层职责与边界如下：

- **契约层（`contract/`）**：定义内嵌 MCP 传输契约、传输层鉴权注入接口，以及可选的 `Model` / `Memory` 替换端口。零业务依赖、零 `hbots` 概念，不依赖 `botcore`、`telegram` 或 `hbot`。
- **单 Bot 微内核（`botcore/`）**：对标 `botgate/` 的纯 Go 嵌入式微内核库，整个模块对外**只暴露根包**。`llm`、`memory`、`loop` 与 `mcp` 都是微内核完整运行不可缺少的核心器官，因此内聚于 `botcore/internal/`；它不读取配置文件或环境变量，不持有凭据明文，也不包含具体 IM 或 `hbots` 概念。
- **官方起步平级模块（`telegram/`）**：顶层平级 Go 模块（扁平布局）。按标准 **MCP + `io.modelcontextprotocol/events`** 实现（收消息推事件唤醒，发消息暴露 `send_message` 工具）。只接收纯 Go `Config`（带 `Validate()`），不读配置/环境变量，不依赖 `botcore` 或 `hbot`；既可通过内存传输内嵌进 `hbot` 实现单二进制开箱即用，也可独立运行为标准 MCP Server。**删除该模块不影响 `botcore` 与 `hbot` 完整性**。
- **唯一装配层与宿主二进制（`hbot/`）**：仓库对外唯一二进制（对标 `hbots/`）。负责加载配置与环境变量、按 `bot_id + endpoint` 在 `vault/` 中隔离保管并注入凭据、通过 `host/` 管理 `1..N` 个 Bot 的生命周期与轻状态包迁移、在 `app/` 中装配 `botcore`、`telegram/` 与外部 MCP 端点，并通过薄 CLI 外壳提供运维与启停命令。

---

## 2. 核心设计原则

1. **零 `hbots` 耦合与可删除性测试**：
   - `contract/`、`botcore/` 与 `hbot/` 核心包中**不出现任何 `hbots` 专属概念**（无 `pipeline`、`query/cmd` 二分、`notify.pull`、`hbots_token` 等术语与代码）；不设过渡性专属适配层。
   - **模块划分遵循「可删除性测试」**：删掉后系统不再完整的核心能力（`llm`、`memory`、`loop`、`mcp`）内聚在 `botcore/internal/`；删掉后核心依然完整的可选连接器（如 `telegram/`）作为平级独立模块存在。
2. **对外接入口收敛为标准 MCP**：不再分别设计互不相通的 Tool 插件、Webhook 插件与 IM Channel 插件体系。工具调用、资源读取、元数据变更通知、异步事件唤醒与长耗时任务跟踪，全部收敛为标准 MCP 的双向交互模型。
3. **凭据与推理上下文物理隔离**：宿主 `vault/` 保管所有端点与起步模块的访问凭据，仅在装配期通过不透明传输层注入器（如 HTTP `RoundTripper` / 鉴权提供器）交给 `mcp` 传输层或内嵌模块；`botcore` 的 Prompt、工具返回、记忆与日志均无法读取凭据明文。
4. **内核自包含与最小公开 API**：`botcore` 根包仅暴露极简入口（`New`、`WithEndpoint`、`WithEmbeddedMCP`、`WithModel`、`WithMemory`、`Run`、`Close` 及少量核心选项与哨兵错误），仅依赖 `botcore` 与 `contract` 即可被任意 Go 项目独立嵌入运行。
5. **单一装配层与零配置耦合**：配置文件解析、环境变量覆盖、默认值合并、CLI 解析与服务托管全部集中在 `hbot/`；`contract/`、`botcore/`、`telegram/` 均只接收调用方填好的纯 Go `Config`。
6. **轻状态包与休眠低成本常驻**：所有可迁移状态收敛为单 Bot 本地目录，空闲时卸载活跃推理上下文进入休眠，依赖 MCP 事件驱动按需唤醒，天然支持从单机 `N = 1` 扩展到 `N > 1` 及跨宿主机迁移。
7. **不重复建设人类前端 UI**：人类操作与审批界面复用 `hbots client tui`、CLI 或现有 IM 渠道，`hbot` 专注于 Bot 运行时与控制面，不引入前端 UI 或重型 RPC 框架。

---

## 3. 对外统一协议：MCP 一等公民与能力协商

`botcore/internal/mcp/` 内置标准 MCP 客户端引擎，对所有外部端点（无论 `hbots /mcp`、`telegram/`、社区 MCP Server 还是企业内部系统）采取统一的**能力协商与渐进增强**策略：

| 层级 | 协议 / 扩展 | 行为与用途 | 协商回退 |
| --- | --- | --- | --- |
| **核心基础层** | MCP `2025-11-25` Streamable HTTP、`2026-07-28` 无状态规范、`stdio` | 工具发现与调用（`tools/list`、`tools/call`）、资源读取（`resources/read`） | 任何标准 MCP Server（含当前版本 `hbots /mcp`）均可零适配直连 |
| **元数据变更通知** | `POST subscriptions/listen`（`2026-07-28` 无状态规范） | 发起 SSE 长连接接收 `notifications/tools/list_changed`、`notifications/resources/updated`，感知热更新（如新流水线发布） | 服务端不支持时跳过长连接订阅，按需手动刷新 |
| **事件主动唤醒** | `io.modelcontextprotocol/events`（SEP-3415，Beta 扩展） | 经 `events/list` 发现事件（含 `inputSchema` 与 `payloadSchema`）；按能力协商选用 `events/poll`、`events/stream` 或 `events/subscribe`；持久化 `cursor` 与 `eventId` 实现断线 gap 恢复与幂等去重 | 服务端不支持时，不建立事件订阅，仅作为按需调用的工具端点 |
| **长耗时异步任务** | `io.modelcontextprotocol/tasks` | 跟踪持久化 Task 句柄（`tasks/get`、`tasks/update`、`tasks/cancel`），支持 `working`、`input_required`、`completed`、`failed`、`cancelled` 等状态 | 服务端不支持时按普通同步/异步工具返回处理 |

### 三种 Events 投递模式与部署场景匹配

- **`events/poll`（带游标拉取）**：适合部署在 Mac mini、家庭宽带或企业 NAT 后的无公网入口环境；由宿主低开销定时轮询游标，无新事件不唤醒 LLM（0-Token）。
- **`events/stream`（长连接流式推送）**：适合进程内内存通道、本地 `stdio` 子进程或支持长连接的常驻会话。
- **`events/subscribe`（Webhook 回调注册）**：适合拥有公网 HTTPS 入口的云端常驻部署，由服务端签名 POST 推送至宿主回调入口。

### 与 IM 渠道及 `hbots` 的统一映射

- **IM 渠道（以 `telegram/` 为例）**：
  - 人类发来消息 → 经 `io.modelcontextprotocol/events` 推入唤醒事件；
  - Bot 回复消息 → 调用该 MCP 端点的 `send_message` 工具。
- **`hbots` 接入**：
  - 当前直接作为标准 Streamable HTTP MCP 端点配置接入；
  - 未来 `hbots` 补齐 `subscriptions/listen`、`io.modelcontextprotocol/events` 或 `io.modelcontextprotocol/tasks` 后，`hbot` 无需改代码即可通过能力协商自动启用。

---

## 4. 运行机制：凭据隔离、休眠唤醒与轻状态包迁移

### 4.1 实例级凭据隔离（`vault/`）

- 凭据按 `(bot_id, endpoint_id)` 二元组隔离保存在宿主 `hbot/internal/vault/`（配置文件目录权限 `0700`，敏感文件权限 `0600`）。
- 支持 Bearer Token、OAuth 2.1（PKCE S256 / Refresh Token 轮换，含 `hbots` 现有 OAuth 接入模式）及内嵌起步模块凭据（如 Telegram Bot Token）。
- 注入路径严格限定在传输层：宿主为每个端点构造不透明鉴权注入器（HTTP `RoundTripper` / Token Provider）传递给 `botcore` 的 MCP 引擎或 `telegram/` 配置，推理内核内部只看到端点名称与工具 Schema。

### 4.2 事件驱动休眠与唤醒

1. **监听等待（0-Token 休眠）**：没有待处理事件时，`botcore` 卸载活跃上下文内存，仅保持极轻的 MCP 事件监听（`events/stream`、`events/poll` 定时器或 `events/subscribe` 回调监听）。
2. **事件到达与幂等去重**：收到新事件后，先基于 `(endpoint_id, eventId)` 去重并按 `bot_id` 串行投递。
3. **推理与行动（`loop`）**：从 `memory` 加载最新 Checkpoint 与相关长期记忆，组装上下文调用 `llm`，按需执行 MCP `tools/call` 或更新 `tasks`。
4. **落盘再休眠**：本轮推理结束后，原子持久化更新后的记忆、Checkpoint 与最新事件 `cursor`，释放活跃上下文重新进入休眠。

### 4.3 轻状态包规范与跨宿主机迁移

单个 Bot 的全部可迁移状态严格收敛于 `~/.hbot/bots/<bot_id>/` 单一目录（不包含宿主机绝对路径与可选工作环境状态）：

```text
~/.hbot/bots/<bot_id>/
├── manifest.json     # Bot 身份标识、状态包 Schema 版本、已挂载端点引用（不含凭据明文）
├── state.db          # modernc.org/sqlite：会话上下文、Checkpoint、任务跟踪、事件游标与去重表
└── memory/           # Markdown 长期记忆与结构化笔记文件
```

- **单机与多 Bot 统一形态**：`hbot/internal/host/` 统一按 `bot_id` 调度实例；`N = 1` 为单机个人起步，`N > 1` 自然扩展为多 Bot 控制面。
- **跨宿主机迁移（Mac mini ↔ 云服务器）**：停用源宿主上的目标 Bot 实例 → 导出轻状态包目录 → 同步至目标宿主 → 核对/注入目标宿主 `vault/` 中对应凭据 → 启动实例并从持久化 `cursor` 与 Checkpoint 无缝续跑。

---

## 5. 目录结构

```text
.
├── go.work                   # 扁平 Go workspace，纳管以下 4 个独立模块
├── Makefile                  # build / test / lint / check / sync / clean
├── .goreleaser.yaml          # 跨平台单二进制发布配置
├── contract/                 # 零业务依赖、零 hbots 概念的极简契约模块
├── botcore/                  # 纯 Go 嵌入式单 Bot 微内核模块（对外仅暴露根包）
│   ├── botcore.go            # New / WithEndpoint / WithEmbeddedMCP / WithModel / WithMemory / Run / Close
│   ├── config.go             # Config 与 Validate
│   ├── options.go            # Option 定义
│   ├── types.go              # 对外公开类型与哨兵错误
│   ├── internal/
│   │   ├── core/             # 领域模型、推理预算、事件与能力注册表（零同级 internal 依赖）
│   │   ├── loop/             # LLM + Harness 推理循环、上下文拼装与休眠唤醒推进
│   │   ├── llm/              # 内置 OpenAI / Anthropic 兼容 HTTP+SSE 客户端
│   │   ├── memory/           # 轻状态包存储（modernc.org/sqlite + Markdown + Checkpoint + Cursor）
│   │   └── mcp/              # 一等公民 MCP 客户端引擎（stdio/HTTP + listen + events + tasks）
│   └── tests/                # 仅使用内存 Mock MCP（Tools/Events/Listen/Tasks）的纯内核 E2E 测试
├── telegram/                 # 官方起步平级模块（标准 MCP + io.modelcontextprotocol/events，可内嵌/独立）
└── hbot/                     # 唯一装配层与宿主二进制
    ├── cmd/hbot/             # 薄 CLI 外壳（init / start / stop / status / bot / migrate / version）
    └── internal/
        ├── config/           # koanf/v2 配置与环境变量加载（~/.hbot/，0700/0600）
        ├── vault/            # 通用实例级凭据隔离保管与传输层鉴权注入
        ├── host/             # 1..N Bot 生命周期管理、休眠回收、轻状态包导出/导入迁移
        └── app/              # 唯一装配层：组装 botcore、telegram 与外部 MCP 端点
```

---

## 6. 依赖边界与静态守卫

所有模块均参照 `hbots` 配置 `golangci-lint` v2（`depguard`），并在 `make lint` / `make check` 与 CI 中强制执行：

| 模块 / 包 | 禁止依赖 | 约束目的 |
| --- | --- | --- |
| `contract/` | `botcore/`、`telegram/`、`hbot/`、配置/CLI 库及任何业务依赖 | 保持契约零依赖、零 `hbots` 概念 |
| `botcore/internal/core/` | `botcore/internal/{loop,llm,memory,mcp}` | 强制 `botcore` 内部单向 DAG，底层领域模型保持纯粹 |
| `botcore/`（全部包） | `hbot/`、`telegram/`、`koanf`、`viper`、`cobra`、`pflag` 等配置/CLI 库 | 保证微内核可独立嵌入、零配置耦合、零具体 IM 耦合 |
| `telegram/` | `botcore/`、`hbot/`、`koanf`、`viper`、`cobra`、`pflag` 等配置/CLI 库 | 保证起步模块仅依赖 `contract/`（及标准协议库），随时可删除或迁出独立仓库 |
| `hbot/cmd/` | `botcore/`、`contract/`、`telegram/` | 强制 `cmd/` 为薄 CLI 外壳，经 `hbot/internal/` 调用 |
| `hbot/`（非 `cmd/` 包） | `hbot/cmd/` | 禁止业务/装配包反向导入 CLI 入口 |

**纯内核独立性测试**：`botcore/tests/` 仅允许使用内存 Mock 的 MCP 端点（覆盖 `tools/*`、`subscriptions/listen`、`events/*` 与 `tasks/*`）及 Mock `Model` 完成端到端闭环验证，确保内核在 CI 层永远独立于 `hbots` 和任何具体 IM 服务。

---

## 7. 技术栈与生态扩展原则

### 技术栈（完全对齐 `hbots`）

| 层面 | 选型 | 说明 |
| --- | --- | --- |
| **语言与构建** | 纯 Go（零 CGO）+ 顶层扁平 `go.work` | 与 `hbots` 工程习惯完全一致 |
| **本地持久化** | `modernc.org/sqlite` + Markdown | 无 CGO，跨 macOS / Linux / Windows 单二进制部署 |
| **宿主基础设施** | `cobra`、`pflag`、`koanf/v2`、`kardianos/service`、`gofrs/flock` | 仅允许在 `hbot/` 中引入 |
| **外部协议与 LLM** | 标准库 `net/http` + SSE（MCP & OpenAI/Anthropic 兼容协议） | 零重型 RPC 或 Agent 框架依赖 |
| **质量与发布** | `golangci-lint` v2（`depguard`）+ `Makefile` + `goreleaser` | 强制边界守卫与跨平台单文件发布 |

### 生态扩展原则

- 主仓库保持极度克制，除 `contract/`、`botcore/`、`hbot/` 三个核心模块外，仅保留最小官方起步模块 `telegram/`。
- 后续飞书、钉钉、Slack、邮件或企业内部系统连接器，**统一在独立仓库中以标准 MCP + `io.modelcontextprotocol/events` Server 实现**，通过 `stdio` 或 Streamable HTTP 即插即用。
- `telegram/` 本身同样遵循标准 MCP 接口，未来如需拆分为独立仓库，可零成本平移。
