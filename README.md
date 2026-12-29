# HBot

**开源、极简、可定制的单一主体（Single Mind）数字员工微内核与控制面底座——对外纯双管标准 MCP（入：`Events`，出：`Tools`），可零依赖独立起步，也可与 `hbots` 零耦合原生配合。**

[设计理念与演进愿景](./VISION.md) · [架构设计](./ARCHITECTURE.md) · [核心术语](./GLOSSARY.md)

```mermaid
flowchart TB
    subgraph Host["hbot（唯一宿主二进制与控制面底座）"]
        CLI["薄 CLI 外壳（server / ops / version）"]
        Server["server（app / bots / config / host / opsapi）"]
        Client["client（config / ops）"]
    end

    subgraph Sec["secret（顶层独立凭据模块）"]
        Secret["SQLite WAL 逐条 AES-256-GCM / X25519 信封 / AuthInjector"]
    end

    subgraph Kernel["botcore（单一主体嵌入式微内核，仅暴露根包与唯一装配层）"]
        Loop["loop（单协程事件循环 + O/T/A 协程调度）"]
        Timeline["timeline（上下文组装与滚动压缩）"]
        Inbox["inbox（收件箱去重/未读/失败记账 + inbox__* 工具）"]
        Star["star（Starlark 编排沙箱 + harness__*_program 工具）"]
        LLM["llm（OpenAI / Anthropic + 带外护栏 + 协议修复）"]
        State["state（SQLite WAL v3：timeline / inbox / cursors / programs）"]
        MCP["mcp（纯双管 MCP：Tools + SEP-3415 Events + Registry）"]
    end

    subgraph Starter["可替换起步标准 MCP 组件（顶层平级模块）"]
        TG["telegram（收发消息）"]
        Notes["notes（Markdown 记忆）"]
        WB["workboard（活跃任务板）"]
        Clk["clock（时间与闹钟）"]
    end

    subgraph External["外部标准 MCP 端点（即插即用）"]
        Hbots["hbots /mcp（确定性流水线 / 审批 / 审计）"]
        Others["社区与企业 MCP Server"]
    end

    Host --> Kernel
    TG -.->|"net.Pipe 标准 MCP"| MCP
    Notes -.->|"net.Pipe 标准 MCP"| MCP
    WB -.->|"net.Pipe 标准 MCP"| MCP
    Clk -.->|"net.Pipe 标准 MCP"| MCP
    MCP <-->|"Events (入) / Tools (出)"| Hbots
    MCP <-->|"Events (入) / Tools (出)"| Others
```

## 核心特性

- **单一主体（Single Mind）**：彻底废除按聊天窗口割裂的 `SessionID`，整个 Bot 共享一条连续时间线（`timeline` + 滚动摘要 `timeline_summary`），跨渠道事件（Telegram / Clock / `hbots`）自然互通。
- **7 个单职责零横向依赖子包**：`botcore/internal/` 按单一职责拆为 `loop`（调度）、`timeline`（上下文与压缩）、`inbox`（收件箱与工具）、`star`（编排沙箱与程序工具）、`llm`（模型适配与带外护栏）、`mcp`（MCP 客户端与注册表）、`state`（SQLite 持久化），彼此严禁横向 `import`，仅在根包 `botcore/` 按接口装配。
- **持久化 `Inbox` 与休眠门禁**：事件落盘 `inbox`（`unread`）与推进上游 `cursor` 在同一 SQLite 事务完成（触达即签收）；默认 Starlark 编排策略要求模型显式调用 `inbox__mark_read` 后才放行压缩收尾，失败自动重试并有死信保护。
- **Starlark 可编程编排**：内置限步且全局冻结的 `star` 沙箱，通过 `on_event(state, event)` 返回结构化指令（替代旧 `hooks` / `routines` / `EventTriage`）；支持 `harness__get_program` / `harness__set_program` 运行期校验热替换并持久化到 `programs` 表（v3）。
- **带外模型护栏与协议修复**：调用频率窗口、Token 窗口预算、瞬时错误重试（`WithGuard`）与 `assistant(tool_calls)` ↔ `tool_result` 邻接修复（`sanitizeMessages`）全部收敛在 `llm` 层，不侵入主循环。
- **纯双管标准 MCP 与起步套件**：默认内嵌 `telegram`、`notes`（含按名稳定读改如 `AGENTS.md` + 关键词搜索）、`workboard`（活跃任务真相）与 `clock`（时间与跨天持久化闹钟），随时可关闭并替换为外部 MCP。
- **凭据物理隔离**：顶层 `secret/` 按 `(bot_id, scope)` 在 SQLite WAL 中逐条 AES-256-GCM 加密保管密钥（AAD 绑定身份，支持 X25519 信封写入与外置主密钥），仅在 HTTP `RoundTripper` 边界注入，推理上下文永不可见。
- **本机与远程双模式运维**：`hbot/internal/server/opsapi` 提供默认关闭的 `/v1/ops/*` 远程控制面（`server.ops_addr`）、一次性内存配对码（`hbot server pair` → `hbot ops pair`）与 Admin Token 鉴权；支持单 Bot 启停/重启、X25519 密文写密钥、Hook 接管、日志查看与轻状态包流式迁移。

## 仓库结构（扁平 `go.work` 八模块）

```text
hbot/ (go.work)
├── contract/     # 仅依赖 Go 标准库的 SEP-3415 MCP 事件线协议模块
├── botcore/      # 纯 Go 单一主体微内核库（仅暴露根包，含 loop / timeline / inbox / star / llm / mcp / state，零横向依赖）
├── secret/       # 顶层独立加密凭据模块（零仓库内依赖，SQLite WAL 逐条 AAD + X25519 信封 + AuthInjector）
├── telegram/     # 顶层平级官方起步模块（标准 MCP + Events，游标用真实 update.ID）
├── notes/        # 顶层平级官方起步模块（零仓库内依赖，Markdown 笔记精确读改 + 关键词搜索）
├── workboard/    # 顶层平级官方起步模块（零仓库内依赖，活跃任务真相卡片）
├── clock/        # 顶层平级官方起步模块（当前时间 + 持久化闹钟与 clock.wakeup 事件）
└── hbot/         # 唯一宿主二进制（cmd/hbot + internal/{localipc, server/*, client/*}）
```

## 文档导航

| 我想…… | 看这份文档 |
| --- | --- |
| 了解设计理念、双运行模式、伴生模块愿景与典型场景 | [VISION.md](./VISION.md) |
| 了解八模块拓扑、7 个单职责微内核包、Starlark 编排与 `depguard` 守卫 | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| 查阅项目统一核心术语与分层命名 | [GLOSSARY.md](./GLOSSARY.md) |

## 常驻运行（macOS Mac mini / Linux）

`hbot server` 对标 `hbots server`，提供 Unix 控制 Socket（`~/.hbot/control.sock`）、后台守护与用户级系统服务托管（macOS `launchd` / Linux `systemd`）：

```bash
# 编译并安装到 ~/.local/bin/hbot（支持 INSTALL_DIR=... 覆盖）
# 建议先安装再执行 service install，让 launchd 指向稳定路径而非仓库 .bin/hbot
make install

# 后台守护方式
hbot server start          # 后台启动并等待就绪（日志写入 ~/.hbot/server.log）
hbot server status         # 通过 control.sock 查询运行状态
hbot server logs -n 50 -f  # 查看 / 实时跟踪日志
hbot server restart        # 平滑重启
hbot server stop           # 优雅停止

# 系统开机自启 / 崩溃自动拉起（User LaunchAgent）
hbot server service install
hbot server service start
hbot server service status
```

## 关联项目

- [`hbots`](https://github.com/SongZihuan/hbots)：面向 AI Bot 与人类平权协作的零密钥带外动作网关与确定性工作流中枢。

## 许可证（License）

本项目按 MIT 与 Apache-2.0 双许可发布，使用者可任选其一；外部贡献默认同样按该双许可发布，无需额外签署 CLA。

Licensed under either of:

* Apache License, Version 2.0 ([LICENSE-APACHE](LICENSE-APACHE) or https://www.apache.org/licenses/LICENSE-2.0)
* MIT license ([LICENSE-MIT](LICENSE-MIT) or https://opensource.org/licenses/MIT)

at your option.

### Contribution

Unless you explicitly state otherwise, any contribution intentionally submitted for inclusion in the work by you, as defined in the Apache-2.0 license, shall be dual licensed as above, without any additional terms or conditions.
