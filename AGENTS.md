# AGENTS.md

本仓库对 Agent 与人工改动共用同一套可读性与注释约束。当前 lint 门禁先在 `botcore/` 试点；本地与 CI 使用 golangci-lint v2.16.0。在 `botcore/` 目录执行：

```bash
golangci-lint run --config ../.golangci.yml ./...
```

## Lint 硬门禁

- 单文件不超过 400 行（`revive` `file-length-limit`，按物理行统计，含空行与注释）。
- 单函数不超过 100 行、60 条语句（`funlen`）。
- 认知复杂度不超过 25（`gocognit`）。
- `if` 嵌套不超过 4 层（`nestif`）。
- `godoclint` 强制包注释，以及导出与未导出符号的文档注释。
- `revive` 禁止 `flag-parameter`（布尔参数做控制耦合分支）。
- 单函数参数不超过 4 个（`argument-limit`）；超过时收成具名 Input / Options 结构体。
- 单函数返回值不超过 3 个（`function-result-limit`）；超过时收成具名结果结构体。
- `_test.go` 排除上述 revive / funlen / gocognit / nestif / godoclint 检查。

## 注释与签名约定

- 中文注释优先写清该符号在主流程中的角色，以及为什么这样设计。
- 非显然参数（开关、枚举、带约束的字符串）以及非 `error` 返回值，须在注释中说明业务含义；必要时用具名返回值。
- 配置与状态结构体字段补中文注释，写清作用与默认值。
- 避免为了省几行重复代码，把日志文案字符串或控制布尔值塞进业务函数签名；用语义明确的枚举或模式类型表达分支。
- 仅在确实受外部接口签名限制的极个别场景，才允许说明原因后用 `//nolint` 豁免。
