# HBot 名词表（Glossary）

本文档定义 HBot 的统一核心概念、架构分层术语与协作生态名词，确保文档、代码命名与日常沟通保持一致。与 `hbots` 相关的术语可同时参考 `hbots` 仓库的 `GLOSSARY.md`。

## 概念分层

```text
HBot（宿主二进制与控制面底座：hbot/cmd/hbot + hbot/internal/{config,vault,host,app}）
  │  加载配置、隔离保管凭据、调度 1..N 个 Bot 生命周期、迁移轻状态包
  ├── 装配可选起步平级模块：telegram/（标准 MCP + Events，可内嵌亦可独立运行）
  └── 按配置接入外部标准 MCP 端点（hbots /mcp、独立 IM MCP Server、SaaS MCP 等）
  ▼
BotCore（*botcore.Instance，纯 Go 嵌入式单 Bot 微内核库，对外仅暴露根包）
  ├── Core（botcore/internal/core：领域模型、预算、事件与能力注册表）
  ├── Loop（botcore/internal/loop：LLM + Harness 推理循环、休眠与唤醒推进）
  ├── LLM（botcore/internal/llm：内置 OpenAI/Anthropic 兼容 HTTP+SSE 客户端）
  ├── Memory（botcore/internal/memory：轻状态包 SQLite + Markdown + Checkpoint + Cursor）
  └── MCP Engine（botcore/internal/mcp：Core + subscriptions/listen + events + tasks）
  ▼
Contract（github.com/.../hbot/contract：零业务依赖、零 hbots 概念的极简契约层）
```

---

## 一、架构与代码层术语

| 层级 | 中文名 | 英文 / 代码标识 | 职责与定义 |
| :--- | :--- | :--- | :--- |
| **装配宿主** | **应用装配层** | `App` (`hbot/internal/app`) | HBot 唯一总装配层：读取配置，实例化 `vault`、`host`、`botcore`、可选 `telegram` 及外部 MCP 端点传输层。 |
| **控制面** | **宿主调度器** | `Host` (`hbot/internal/host`) | 管理 `1..N` 个 Bot 实例的启动、停止、健康监测、空闲休眠回收以及轻状态包导出/导入迁移。 |
| **安全隔离** | **凭据隔离库** | `Vault` (`hbot/internal/vault`) | 通用的实例级凭据存储，按 `(bot_id, endpoint_id)` 隔离保管 Bearer Token、OAuth 2.1 令牌及内嵌模块凭据；仅在传输层注入，`botcore` 推理上下文不可见。 |
| **内核门面** | **单 Bot 微内核** | `BotCore` (`botcore`, `*botcore.Instance`) | 对标 `botgate` 的纯 Go 嵌入式微内核库，对外仅暴露根包；内聚 `core`、`loop`、`llm`、`memory`、`mcp`，零外部依赖也可完整运行。 |
| **内核底层** | **核心域** | `Core` (`botcore/internal/core`) | 领域模型、推理预算、事件模型与能力注册表，禁止反向依赖其他 `botcore/internal/*` 同级子包。 |
| **推理编排** | **推理循环** | `Loop` (`botcore/internal/loop`) | 极简 LLM + Harness 执行循环：消费唤醒事件、加载记忆与 Checkpoint、调用模型与 MCP 工具、落盘后进入休眠。 |
| **模型接入** | **内置模型客户端** | `LLM` (`botcore/internal/llm`) | 内置于 `botcore` 的纯 HTTP + SSE 模型客户端（兼容 OpenAI / Anthropic 接口），支持通过 Option 按端口替换。 |
| **状态存储** | **记忆与状态引擎** | `Memory` (`botcore/internal/memory`) | 基于 `modernc.org/sqlite` 与 Markdown 文件管理单 Bot 的轻状态包（上下文、长期记忆、Checkpoint 与事件游标）。 |
| **协议引擎** | **MCP 客户端引擎** | `MCP Engine` (`botcore/internal/mcp`) | `botcore` 一等公民外部接入引擎，实现标准 MCP 核心协议并按能力协商渐进增强 `subscriptions/listen`、`events` 与 `tasks`。 |
| **契约层** | **契约模块** | `Contract` (`contract/`) | 零业务依赖、零 `hbots` 概念的独立模块，定义内嵌 MCP 传输契约、鉴权注入及可选 `Model` / `Memory` 替换端口。 |
| **起步模块** | **Telegram 模块** | `Telegram` (`telegram/`) | 平铺在仓库顶层的官方起步模块，按标准 MCP + `io.modelcontextprotocol/events` 实现；可内存内嵌进 `hbot` 或独立运行，删除不影响核心完整性。 |
| **迁移单元** | **轻状态包** | `Light State Bundle` (`~/.hbot/bots/<bot_id>/`) | 与宿主机及可选工作环境解耦的单 Bot 最小状态集合，含 `manifest.json`、`state.db` 与 `memory/`（不含凭据明文），支持 Mac mini ↔ 云快速迁移。 |

---

## 二、MCP 协议与唤醒术语

| 术语 | 协议标识 / 字段 | 定义与作用 |
| :--- | :--- | :--- |
| **元数据订阅流** | `POST subscriptions/listen` | MCP `2026-07-28` 无状态规范引入的显式 SSE 订阅流，用于接收 `notifications/tools/list_changed`、`notifications/resources/updated` 等热更新通知。 |
| **MCP 事件扩展** | `io.modelcontextprotocol/events` | SEP-3415（Beta）定义的主动事件推送扩展：经 `events/list` 发现事件 Schema，支持 `events/poll`（拉取）、`events/stream`（流式推送）、`events/subscribe`（Webhook 回调）三种投递模式。 |
| **事件游标** | `Event Cursor` (`cursor` + `eventId`) | 每次事件投递携带的不透明游标与唯一 ID，持久化于 `state.db` 中，用于断线重连后的 gap 恢复与 at-least-once 幂等去重。 |
| **MCP 任务扩展** | `io.modelcontextprotocol/tasks` | 长耗时异步操作扩展，通过持久化 Task 句柄（`tasks/get`、`tasks/update`、`tasks/cancel`）管理 `working`、`input_required`、`completed`、`failed`、`cancelled` 状态。 |

---

## 三、协作生态与演进概念

| 术语 | 定位 | 定义与说明 |
| :--- | :--- | :--- |
| **人机同构** | 治理与协议原则 | AI Bot 与人类在组织治理上平权，共享同一套权限、审批、审计与传输链路。HBot 不重复建设人类前端 UI，人类侧依托 `hbots client tui`、CLI 与现有 IM。 |
| **`hbots` 传输客户端** | 终端组件（规划中） | 安装在可选工作环境或人类电脑上、持 `hbots` 原生身份主动回连服务器的客户端，承担双向文件与数据传输并穿透 NAT。 |
| **本地路径鉴权** | `Local ACL`（规划中） | 终端 `hbots` 客户端上的本地目录白名单策略，限定流水线允许读取与写入的具体路径范围，与服务端权限组成双向零信任防线。 |
| **双运行模式** | 执行策略 | **本地环境模式**（灵活优先，授权工作环境目录内本地执行）与 **网关带外模式**（安全优先，密钥注入与高敏数据操作在 `hbots` 网关带外全透明完成）。 |
| **黑盒工作环境** | 可选伴生模块（规划中） | 经 `hbots` 按需申请的员工电脑（Linux / macOS / Windows 或未来 AI-native 形态），与 Bot 大脑物理脱离，仅驻留轻量脚手架与 `hbots` 传输客户端。 |
| **按需单窗投送** | 人机协助机制（规划中） | 内建于工作环境模块的类 X11 单窗投影能力：遇滑块验证码、MFA 等交互卡点时仅投送目标窗口或视口给人类协助，完成后立即关闭并交还控制权。 |
| **`BotDrive` / `BotDevs`** | 公共设施（规划中） | `hbots` 生态中规划的企业受控资料存储（`BotDrive`）与独立沙箱容器算力服务（`BotDevs`，用于运行 Codex 等重型外部编码 Agent）。 |
