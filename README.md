# HBot

**开源、极简、可定制的单一主体（Single Mind）数字员工微内核与控制面底座——对外纯双管标准 MCP（入：`Events`，出：`Tools`），可零依赖独立起步，也可与 `hbots` 零耦合原生配合。**

[设计理念与演进愿景](./VISION.md) · [架构设计](./ARCHITECTURE.md) · [核心术语](./GLOSSARY.md)

```mermaid
flowchart TB
    subgraph Host["hbot（唯一宿主二进制与控制面底座）"]
        CLI["薄 CLI 外壳（server / ops / version）"]
        Server["server（app / botruntime / opsapi / config）"]
        Client["client（config / ops）"]
    end

    subgraph Sec["secret（顶层独立凭据模块）"]
        Secret["SQLite WAL 逐条 AES-256-GCM / X25519 信封 / AuthInjector"]
    end

    subgraph Kernel["botcore（单一主体嵌入式微内核，仅暴露根包与唯一装配层）"]
        Engine["engine（纯 Go 同步常驻主循环 + 统一待办队列 + cron + timeline + memory）"]
        Store["store（SQLite WAL + memory/ Markdown）"]
        LLM["llm（OpenAI / Anthropic + WithGuard + 协议修复）"]
        MCP["mcp（纯双管 MCP：Tools + SEP-3415 Events + Registry）"]
    end

    subgraph Starter["可替换起步标准 MCP 组件（顶层平级模块）"]
        TG["telegram（收发消息）"]
        IRC["irc（开发私聊）"]
    end

    subgraph External["外部标准 MCP 端点（即插即用）"]
        Hbots["hbots /mcp（确定性流水线 / 审批 / 审计）"]
        Others["社区与企业 MCP Server"]
    end

    Host --> Kernel
    TG -.->|"net.Pipe 标准 MCP"| MCP
    IRC -.->|"net.Pipe 标准 MCP"| MCP
    MCP <-->|"Events (入) / Tools (出)"| Hbots
    MCP <-->|"Events (入) / Tools (出)"| Others
```

## 核心特性

- **单一主体（Single Mind）**：彻底废除按聊天窗口割裂的 `SessionID`，整个 Bot 共享一条连续时间线（`timeline` + 滚动摘要 `timeline_summary`），跨渠道事件（Telegram / 内置 `cron` / `hbots`）自然互通。
- **对称的 4 包六边形微内核**：`botcore/internal/` 精简为 `engine`（纯 Go 同步常驻主循环 + 统一待办队列 + `timeline` + `memory`，零第三方依赖）、`store`（SQLite WAL + Markdown）、`llm`（模型适配 + `WithGuard` + `sanitizeMessages`）、`mcp`（MCP 客户端与注册表），彼此严禁横向 `import`。
- **统一持久化待办队列**：合并原 `inbox` 与 `todo` 为单一 SQLite `todos` 表；外部观察入队与推进上游 `cursor` 在同一 SQLite 事务完成（触达即签收）。每条待办只有两个出路：处理完清掉（`todo__complete` / `todo__abandon`），或挂 `cron` 延后并清掉当前待办（`todo__defer` 或 `cron__schedule` 配合清掉）。每轮结束时未处理的待办保留在队列中，下一轮唤醒时在上下文明确提醒模型「这条待办尚未处理，请清掉或挂 cron 延后」；不设唤醒次数上限、死信或待办退避。旧版 `inbox` 表与 `todo.json` / `workboard.json` 在首次升级到 schema v4 时自动迁入 `todos`。
- **任务前后台超时与后台任务管理**：每个工具支持声明前后台超时默认值与上限，模型可在上限内覆盖；前台超时后任务继续在后台运行并立即返回 `job_id` 回执，终态与进程重启中断均在 schema v5 的 `background_jobs` 表与 `todos` 间原子落盘并唤醒主循环，内置 `job__status` 与 `job__cancel`。
- **突发思考转后台与取消**：前台工具执行期间有新事件入队时，可转后台任务立即转入后台返回 `job_id` 回执（并发上限满时取消并标明「副作用不确定」），不可转后台任务立即取消且不等待协程退出（返回「副作用不确定」）；同一步剩余未执行调用写入配对跳过结果，立即交由模型处理新事件。
- **记忆与待办一等内聚**：长期记忆（`memory/` Markdown，自动置顶 `AGENTS.md`）与统一待办队列（`todos`）作为内核一等能力，每次思考前自动注入记忆快照与待办临时视图。
- **瞬时错误重试与协议修复**：瞬时错误重试（`WithGuard`）与 `assistant(tool_calls)` ↔ `tool_result` 邻接修复（`sanitizeMessages`）全部收敛在 `llm` 层，不侵入主循环。
- **引擎内定时唤醒（`cron`）**：取代独立 `clock` 模块，内置 `cron__schedule` / `cron__cancel` / `cron__list` / `cron__now` 并驱动 `todo__defer`；所有条目持久化在 schema v6 的 `cron_jobs` 表，后台协程零忙轮询，到点原子写入 `todos` 并唤醒主循环（前台工具执行期间触发突发思考）。旧版 `clock.json` 在首次升级时自动迁移并保留备份。
- **纯双管标准 MCP 与起步套件**：默认内嵌 `telegram`（收发消息），随时可关闭并替换为外部 MCP。开发调试可另开 `irc` 通道，连接单独部署的 Ergo，详见 [docs/irc-dev-channel.md](./docs/irc-dev-channel.md)。
- **凭据物理隔离**：顶层 `secret/` 按 `(bot_id, name)` 在 SQLite WAL 中逐条 AES-256-GCM 加密保管密钥（AAD 绑定身份，支持 X25519 信封写入与外置主密钥）。Bot 定义通过 `${secret.名称}` 引用密钥（仅限 `llm.api_key`、`telegram.token`、`irc.token` 以及 MCP 端点的 `headers` / `env` 值），数据库与 `bot get` 仅保存引用原文，真实密钥只在发送请求或启动子进程时注入，推理上下文、日志与事件记录均不可见。
- **远程运维控制面**：`hbot/internal/server/opsapi` 提供 `/v1/ops/*` 远程控制面（`server.ops_addr`，默认监听 `127.0.0.1:8788`，可改为其他地址）、一次性内存配对码（`hbot server pair` → `hbot ops pair`）与 Admin Token 鉴权；支持单 Bot 启停/重启、定义 push/get/delete、X25519 密文写密钥、Hook 接管、日志查看与轻状态包流式迁移。

## 仓库结构（扁平 `go.work` 六模块）

```text
hbot/ (go.work)
├── contract/     # 仅依赖 Go 标准库的 SEP-3415 MCP 事件线协议模块
├── botcore/      # 纯 Go 单一主体微内核库（仅暴露根包，含 engine / store / llm / mcp，零横向依赖）
├── secret/       # 顶层独立加密凭据模块（零仓库内依赖，SQLite WAL 逐条 AAD + X25519 信封 + AuthInjector）
├── telegram/     # 顶层平级官方起步模块（标准 MCP + Events，游标用真实 update.ID）
├── irc/          # 顶层平级 IRC 开发通道（标准 MCP + Events，只作为客户端连接外部服务器）
└── hbot/         # 唯一宿主二进制（cmd/hbot + internal/{common/{localipc,opsapi}, server/*, client/*}）
```

## 文档导航

| 我想…… | 看这份文档 |
| --- | --- |
| 了解设计理念、双运行模式、伴生模块愿景与典型场景 | [VISION.md](./VISION.md) |
| 了解六模块拓扑、4 个对称微内核包、纯 Go 主循环与依赖边界 | [ARCHITECTURE.md](./ARCHITECTURE.md) |
| 查阅项目统一核心术语与分层命名 | [GLOSSARY.md](./GLOSSARY.md) |
| 查看结构化运行事件日志的位置、字段与 jq / DuckDB 查询 | [docs/event-log.md](./docs/event-log.md) |
| 配置 IRC 开发通道并用 IRC 客户端与 bot 对话 | [docs/irc-dev-channel.md](./docs/irc-dev-channel.md) |

## 常驻运行（macOS Mac mini / Linux）

`hbot server` 提供初始化、前台运行、本机配对（`~/.hbot/control.sock`）与用户级系统服务托管（macOS `launchd` / Linux `systemd`）：

```bash
# 编译并安装到 ~/.local/bin/hbot（支持 INSTALL_DIR=... 覆盖）
# 建议先安装再执行 service install，让 launchd/systemd 指向稳定路径而非仓库 .bin/hbot
make install

# 初始化与前台启动（调试用）
hbot server init           # 初始化 ~/.hbot/config.yaml（仅含启动参数）
hbot server start          # 直接在前台运行

# 后台常驻运行（仅通过用户级系统服务托管）
hbot server service install   # 仅安装服务并配置开机/登录后自启，不会立即启动
hbot server service start     # 立即启动服务（install 后需执行此命令）
hbot server service status
hbot server service restart
hbot server service stop
hbot server service uninstall

# 生成一次性内存配对码（供远程客户端 `hbot ops pair` 兑换 Admin Token）
hbot server pair
```

配置布局：`~/.hbot/config.yaml` 只保留启动参数（`home_dir`、`server.ops_addr`，默认监听 `127.0.0.1:8788`，可改为其他地址）。Bot 定义不再放在 `bot.d/` 文件中，而是直接持久化在各个 Bot 现有的 `~/.hbot/bots/<bot_id>/state.db` 数据库（`bot_definitions` 表）里，随状态包导入导出一起迁移，服务重启后自动从数据库加载。

Bot 定义中的数字字段必须使用 YAML 数字类型（不能写成带引号的字符串），未知字段和已删除的旧字段（`secret_scope`、`auth_header`）会被拒绝。

某个 Bot 的定义损坏时，只把该 Bot 标为 failed，Server 与其他 Bot 继续运行。

推荐配置流程（`pair` → `secret set` → `bot check` → `bot push` → `bot start`；客户端配置 `~/.hbot/client.yaml` 仅保存 `ops_url` 与 `ops_token`）：

```bash
hbot ops pair --url http://<host>:<port> --code <code>
printf '%s' 'sk-...' | hbot ops secret set <bot_id> openai_key
hbot ops bot check <bot_id> bot.yaml      # 远程校验定义与密钥引用（不写库，也不启停 Bot）
hbot ops bot push <bot_id> bot.yaml       # 校验定义与密钥引用后写入 state.db；若已在运行则热重启该 Bot
hbot ops bot start <bot_id>               # 启动新创建的 Bot
```

Bot 定义中仅以下字段允许使用 `${secret.名称}` 引用密钥：

```yaml
id: default
llm:
  provider: openai
  model: gpt-4o-mini
  api_key: ${secret.openai_key}
telegram:
  enabled: false
  token: ${secret.tg_token}
irc:
  enabled: false
  token: ${secret.irc_pass}
endpoints:
  - id: remote_mcp
    kind: http
    url: http://127.0.0.1:9000/mcp
    headers:
      Authorization: "Bearer ${secret.mcp_http_token}"
  - id: local_mcp
    kind: stdio
    command: my-mcp-server
    env:
      API_TOKEN: ${secret.mcp_stdio_token}
```

其他字段（如 `system_prompt`、`url`、`command`、`args` 或 `headers`/`env` 的键名）出现 `${secret.` 时 `bot check` 与 `bot push` 会直接报错。引用了不存在的密钥时也会报错并列出缺失的密钥名称，不写入数据库。

其他常用远程管理命令：

```bash
hbot ops status
hbot ops logs -n 50
hbot ops bot list
hbot ops bot check <bot_id> [file|-]      # 远程校验定义（不写库，也不启停 Bot；支持文件或标准输入）
hbot ops bot get <bot_id>                 # 打印数据库中的当前定义（保留引用原文，不含密钥值）
hbot ops bot delete <bot_id>              # 停止并删除数据库中的定义；保留 bots/<bot_id>/ 运行时状态
hbot ops bot start|stop|restart <bot_id>
hbot ops migrate export <bot_id> bot.tar.gz   # 导出含 state.db（含 Bot 定义）的轻状态包
hbot ops migrate import <bot_id> bot.tar.gz   # 导入轻状态包并自动加载其中的 Bot 定义
```

`check` 只做远程校验，不写入数据库、也不启动或重启 Bot；校验失败时返回非零退出码并输出原因。`push` 校验失败不会写入数据库。`delete` 只删除数据库中的定义记录，运行时状态目录默认保留，确认不再需要时可手动删除 `~/.hbot/bots/<bot_id>/`。各级命令的 `--help` 均提供中文说明。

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
