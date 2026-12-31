# 结构化运行事件日志

botcore 把运行过程写成按天切分的 JSONL，供事后复原每一轮思考与工具执行。日志对模型透明：不进入工具列表，也不改变思考和执行流程。写入失败只在普通文本日志里告警，不影响 Bot 运行。

本页描述文件位置、字段、配置，以及用 `jq` / DuckDB 分析的常用查询。

## 文件位置

- 路径：`<DataDir>/events/YYYY-MM-DD.jsonl`
- 宿主默认：`<home>/bots/<bot_id>/events/YYYY-MM-DD.jsonl`
- 日期取写入时刻的本地日历日；跨午夜后下一条写入切到新文件
- 与 `state.db` 完全分开，打开日志时不读写数据库

每行一条 JSON 对象。分析可直接读文件，或交给 `jq`、DuckDB。

## 配置

botcore `Config` 与宿主 `bots[]`：

| 配置 | 默认 | 含义 |
| --- | --- | --- |
| `event_log_disabled` / `EventLogDisabled` | `false` | `true` 时不创建 `events/`，也不写事件 |
| `event_log_retain_days` / `EventLogRetainDays` | `0` → 30 天 | 正数保留最近 N 个日历日（含当天）；负数永久保留 |
| `EventLogSecrets` | 空 | 仅 botcore 装配字段，由宿主从 secret 库填入该 Bot 的已知密钥值，不出现在 YAML |

写入前会替换已知密钥原文、JSON 转义形态、标准 base64，以及常见密钥格式。工具结果超过 64KiB 时截断，并记录原始长度。

## 公共字段

每条事件都有：

- `time`：RFC3339Nano UTC
- `bot_id`：Bot 标识
- `event`：事件类型

按需出现的关联编号：

- `round_id`：同一轮思考与工具执行
- `tool_call_id`：同一次工具调用
- `todo_id` / `cron_id` / `job_id`：待办、定时与后台任务

## 事件类型

事件类型：

| event | 何时写入 | 主要载荷 |
| --- | --- | --- |
| `system_prompt` | 系统提示词相对上次记录发生变化（含首次） | `content` 全文 |
| `context_compact` | 滚动压缩成功写入摘要 | `summary` |
| `round_messages` | 每轮组装上下文之后 | `messages` 本轮新增消息；`message_ids` 本轮用到的时间线编号 |
| `model_think` | 模型返回成功 | `content` 思考全文；`reasoning` 推理 / thinking 全文 |
| `model_usage` | 同上 | `input_tokens` `output_tokens` `total_tokens` `duration_ms` |
| `model_retry` | 模型调用失败且即将重试 | `attempt` `error` |
| `tool_call` | 开始处理一次工具调用 | `tool_name` `arguments` |
| `tool_start` / `tool_end` | 工具开始 / 结束 | `duration_ms` 记在结束事件 |
| `tool_background` | 工具返回 running 回执、转入后台 | `job_id` `status` |
| `tool_result` | 工具配对结果落盘前 | `result`；超长时另有 `result_bytes` `truncated` |
| `todo_in` / `todo_out` | 待办进入 / 离开队列 | `todo_id` `status` `content`；外部消息另有 `source`（endpoint）与 `sender`（发送人） |
| `cron_schedule` / `cron_fire` | cron 安排 / 触发 | `cron_id` `fire_at`；绑定待办时带 `todo_id` |
| `urgent_interrupt` | 前台工具执行期间收到新事件 | `skipped_tool_call_ids` |
| `job_status` | 后台任务状态变化 | `job_id` `tool_call_id` `status` |

## jq 示例

回放某一轮：

```bash
jq -c 'select(.round_id=="1")' ~/.hbot/bots/mybot/events/2026-12-31.jsonl
```

按时间顺序列出一轮的关键节点：

```bash
jq -c 'select(.round_id=="1") | {time,event,tool_call_id,tool_name,content,result}' \
  ~/.hbot/bots/mybot/events/*.jsonl
```

统计工具失败次数：

```bash
jq -r 'select(.event=="tool_result" and .error!=null) | .tool_name' \
  ~/.hbot/bots/mybot/events/*.jsonl | sort | uniq -c
```

统计转入后台的工具：

```bash
jq -c 'select(.event=="tool_background") | {time,round_id,tool_call_id,job_id,tool_name}' \
  ~/.hbot/bots/mybot/events/*.jsonl
```

汇总 token：

```bash
jq -s '[.[] | select(.event=="model_usage") | .total_tokens] | add' \
  ~/.hbot/bots/mybot/events/*.jsonl
```

## DuckDB 示例

```sql
CREATE VIEW events AS
SELECT * FROM read_json_auto('~/.hbot/bots/mybot/events/*.jsonl', format='newline_delimited');

-- 回放某一轮
SELECT time, event, tool_call_id, tool_name, content, result
FROM events
WHERE round_id = '1'
ORDER BY time;

-- 工具失败率
SELECT
  tool_name,
  count(*) FILTER (WHERE error IS NOT NULL) * 1.0 / count(*) AS fail_rate,
  count(*) AS n
FROM events
WHERE event = 'tool_result'
GROUP BY tool_name
ORDER BY fail_rate DESC;

-- 超时转后台次数
SELECT tool_name, count(*) AS n
FROM events
WHERE event = 'tool_background'
GROUP BY tool_name;

-- 每轮 token 与耗时
SELECT round_id, total_tokens, duration_ms
FROM events
WHERE event = 'model_usage'
ORDER BY time;

-- 工具超时：前台超时后转后台，或后台任务 timed_out
SELECT time, event, tool_name, job_id, status
FROM events
WHERE event = 'tool_background'
   OR (event = 'job_status' AND status = 'timed_out')
ORDER BY time;
```
