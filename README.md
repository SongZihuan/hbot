# HBot

**开源、极简、可定制的数字员工（Bot）框架与控制面底座——对外收敛于标准 MCP，可零依赖独立起步，也可与 `hbots` 零耦合原生配合。**

[设计理念与演进愿景](./VISION.md) · [架构设计](./ARCHITECTURE.md) · [核心术语](./GLOSSARY.md)

> 当前状态：Phase 1 产品与架构设计已定稿，即将进入 Phase 2 骨架实现（`go.work` 四模块与最小单机闭环）。

```mermaid
flowchart TB
    subgraph Host["hbot（唯一宿主二进制与控制面底座）"]
        CLI["薄 CLI 外壳"]
        Vault["vault（按 bot_id + endpoint 隔离凭据）"]
        Manager["host（1..N 生命周期 / 休眠回收 / 轻状态包迁移）"]
    end

    subgraph Kernel["botcore（纯 Go 嵌入式微内核，仅暴露根包）"]
        Core["core（领域模型 / 预算 / 注册表）"]
        Loop["loop（LLM + Harness 推理与唤醒循环）"]
        LLM["llm（OpenAI / Anthropic 兼容）"]
        Mem["memory（SQLite + Markdown 轻状态包）"]
        MCP["mcp（Core + subscriptions/listen + events + tasks）"]
    end

    subgraph Starter["可选起步平级模块"]
        TG["telegram（标准 MCP + Events，可内嵌/独立）"]
    end

    subgraph External["外部标准 MCP 端点（即插即用）"]
        Hbots["hbots /mcp（动作网关 / 审批 / 流水线）"]
        Others["社区与企业 MCP Server（含独立仓库 IM 渠道）"]
    end

    Host --> Kernel
    TG -.->|"内存传输 / 标准 MCP"| MCP
    MCP <-->|"标准 MCP（能力协商渐进增强）"| Hbots
    MCP <-->|"标准 MCP（能力协商渐进增强）"| Others
```

## 核心特性与设计定位

- **自包含极简微内核**：`botcore` 内聚 `core`、`loop`、`llm`、`memory`、`mcp`，零外部依赖即可独立嵌入或单机运行；纯 Go 零 CGO（`modernc.org/sqlite`），打包即迁移。
- **对外单一收敛入口（标准 MCP）**：工具调用、资源读取、元数据热更新（`POST subscriptions/listen`）、主动事件唤醒（`io.modelcontextprotocol/events`）与长耗时任务跟踪（`io.modelcontextprotocol/tasks`）全部收敛到标准 MCP，按能力协商渐进增强。
- **零 `hbots` 耦合、开箱独立可用**：`hbot` 不内置任何 `hbots` 专属概念或过渡适配层。无 `hbots` 时，搭配顶层起步模块 `telegram/` 即可在单机跑通「收消息唤醒 → 记忆推理 → 调 MCP 工具 → 回复并休眠」闭环；接入 `hbots` 时仅需配置一个标准 MCP 端点。
- **凭据与推理上下文物理隔离**：宿主 `vault/` 按 `(bot_id, endpoint_id)` 保管凭据并仅在传输层注入，Prompt、工具返回、记忆与日志均无法触及明文凭据。
- **不重复造人类前端 UI**：人机同构作为组织治理与协议原则，人类侧审批与协作界面继续复用 `hbots client tui`、CLI 与现有 IM 渠道。

## `hbot` 与 `hbots` 分工速览

| 维度 | `hbot`（数字员工本体与控制面底座） | `hbots`（组织网关与公共基础设施入口） |
| --- | --- | --- |
| **工作性质** | **非机械化工作**：思考、决策、记忆、规划与跨天异步推进 | **机械化工作**：确定性 Starlark 流水线、零密钥带外执行、审批与审计 |
| **安全角色** | 按实例与端点隔离保管外部访问凭据，与推理上下文物理隔离 | **组织主密钥与治理边界**：统一管理外部系统密钥、权限、配额与审批工单 |
| **协作方式** | 标准 MCP 客户端（按能力协商渐进增强） | 暴露标准 MCP（Streamable HTTP + OAuth 2.1）与 REST |
| **人类界面** | 经 MCP 对接 Telegram 等 IM 渠道 | 提供 `hbots client tui` / CLI 审批工作台与出站通知 |

完整的双向解耦设计、双运行模式、可选黑盒工作环境（含无头优先与按需单窗投送）及典型端到端场景见 [VISION.md](./VISION.md)。

## 规划仓库结构（扁平 `go.work` 四模块）

```text
hbot/ (go.work)
├── contract/     # 零业务依赖、零 hbots 概念的极简契约模块
├── botcore/      # 纯 Go 嵌入式单 Bot 微内核库（仅暴露根包，含 core/loop/llm/memory/mcp）
├── telegram/     # 官方起步平级模块（标准 MCP + Events，可内存内嵌或独立运行，随时可删）
└── hbot/         # 唯一宿主二进制与控制面底座（cmd/hbot + config/vault/host/app）
```

> 仓库保持极度克制，采用扁平顶层模块结构；除起步模块 `telegram/` 外，后续飞书、钉钉、Slack 等 IM 与企业系统连接器统一以标准 MCP + `io.modelcontextprotocol/events` 在独立仓库实现。依赖守卫（`depguard`）与完整分层见 [ARCHITECTURE.md](./ARCHITECTURE.md)。

## 演进路线

- **Phase 1（当前设计已定稿）**：完成四文档体系与扁平四模块架构、MCP 能力协商规范及静态依赖守卫设计。
- **Phase 2（单机最小闭环）**：落地 `contract/`、`botcore/`（含纯 Mock 测试）、`telegram/` 与 `hbot/`，实现无 `hbots` 独立运行与直连 `hbots /mcp`。
- **Phase 3（多 Bot 与跨宿主机迁移）**：完善多 Bot 生命周期调度、轻状态包迁移（Mac mini ↔ 云服务器）与 OAuth 2.1 令牌轮换。
- **Phase 4（伴生生态协同）**：独立仓库扩展更多标准 MCP + Events 渠道连接器，并与 `hbots` 规划中的黑盒工作环境（含按需单窗投送）、终端传输协议、`BotDrive`、`BotDevs` 协同演进。

## 文档导航

| 我想…… | 看这份文档 |
| --- | --- |
| 了解设计理念、双运行模式、伴生模块愿景与典型场景 | [VISION.md](./VISION.md) |
| 了解四模块拓扑、MCP 能力协商、凭据隔离与 `depguard` 守卫 | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| 查阅项目统一核心术语与分层命名 | [GLOSSARY.md](./GLOSSARY.md) |

## 关联项目

- [`hbots`](https://github.com/SongZihuan/hbots)：面向 AI Bot 与人类平权协作的零密钥带外动作网关与确定性工作流中枢。
