# HBot

**开源、极简、可定制的单一主体（Single Mind）数字员工微内核与控制面底座——对外纯双管标准 MCP（入：`Events`，出：`Tools`），可零依赖独立起步，也可与 `hbots` 零耦合原生配合。**

[设计理念与演进愿景](./VISION.md) · [架构设计](./ARCHITECTURE.md) · [核心术语](./GLOSSARY.md)

```mermaid
flowchart TB
    subgraph Host["hbot（唯一宿主二进制与控制面底座）"]
        CLI["薄 CLI 外壳（server / ops / version）"]
        Vault["vault（AES-256-GCM 凭据隔离）"]
        Manager["host（多 Bot 生命周期 / .lock / 轻状态包迁移）"]
    end

    subgraph Kernel["botcore（单一主体嵌入式微内核，仅暴露根包）"]
        Core["core（Engine Actor 双循环 / Inbox / Triage / Hooks / Routines）"]
        LLM["llm（OpenAI / Anthropic 兼容）"]
        Mem["memory（SQLite WAL：timeline / inbox / cursors / hooks / routines）"]
        MCP["mcp（纯双管 MCP：Tools + SEP-3415 Events）"]
    end

    subgraph Starter["可替换起步标准 MCP 组件"]
        TG["telegram（顶层平级：收发消息）"]
        Desk["startermcp（notes / workboard / clock）"]
    end

    subgraph External["外部标准 MCP 端点（即插即用）"]
        Hbots["hbots /mcp（确定性流水线 / 审批 / 审计）"]
        Others["社区与企业 MCP Server"]
    end

    Host --> Kernel
    TG -.->|"net.Pipe 标准 MCP"| MCP
    Desk -.->|"net.Pipe 标准 MCP"| MCP
    MCP <-->|"Events (入) / Tools (出)"| Hbots
    MCP <-->|"Events (入) / Tools (出)"| Others
```

## 核心特性

- **单一主体（Single Mind）**：彻底废除按聊天窗口割裂的 `SessionID`，整个 Bot 共享一条连续时间线（`timeline` + 滚动摘要 `timeline_summary`），跨渠道事件（Telegram / Clock / `hbots`）自然互通。
- **持久化 `Inbox` 与休眠门禁**：事件落盘 `inbox`（`unread`）与推进上游 `cursor` 在同一 SQLite 事务完成（触达即签收）；内置休眠门禁要求模型显式调用 `inbox__mark_read` 后才放行休眠，失败自动重试并有死信保护。
- **Actor 双循环 + 可选小模型前台（`EventTriage`）**：事件采集并发常驻，单一主脑串行推进；支持 `interrupt`（宽限取消 + 诚实记账）、`inject`（步间注入）、`next_turn`、`passive`（积压批处理）与 `drop`。
- **Tool 即 Hook + 模型自编排**：内核自带 3 个纯喂料/门禁 Hook 槽位（`before_system` / `before_wake` / `before_sleep`）与轻量声明式组合宏 `routines`（`routine__*`）；任何外部 MCP Tool 或 `hbots` `.star` 流水线均可主动调用或挂载。
- **纯双管标准 MCP 与起步套件**：默认内嵌 `telegram`、`notes`（含按名稳定读改如 `AGENTS.md` + 关键词搜索）、`workboard`（活跃任务真相）与 `clock`（时间与跨天持久化闹钟），随时可关闭并替换为外部 MCP。
- **凭据物理隔离**：`vault/` 按 `(bot_id, scope)` 加密保管密钥，仅在 HTTP `RoundTripper` 边界注入，推理上下文永不可见。

## 仓库结构（扁平 `go.work` 四模块）

```text
hbot/ (go.work)
├── contract/     # 仅依赖 Go 标准库的极简公共契约模块
├── botcore/      # 纯 Go 单一主体微内核库（仅暴露根包，含 core / llm / memory / mcp）
├── telegram/     # 顶层平级官方起步模块（标准 MCP + Events，游标用真实 update.ID）
└── hbot/         # 唯一宿主二进制（cmd/hbot + config / vault / host / startermcp / app）
```

## 文档导航

| 我想…… | 看这份文档 |
| --- | --- |
| 了解设计理念、双运行模式、伴生模块愿景与典型场景 | [VISION.md](./VISION.md) |
| 了解四模块拓扑、Actor 双循环、Hooks/Routines 与 `depguard` 守卫 | [ARCHITECTURE.md](./ARCHITECTURE.md) |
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