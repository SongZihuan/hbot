// Package botruntime 管理 0..N 个受 suture/v4 托管的 botcore 实例、密钥库、单实例文件锁与轻状态包迁移。
//
// 依赖边界：本包仅依赖 server/config、common/opsapi、botcore、secret、telegram 与 irc，
// 不依赖 server/app 或 server/opsapi。
//
// 宿主通过 [New] 构造 [Runtime]，可传入宿主级 [Options.Supervisor] 将各 Bot 作为平级服务托管，
// 也可留空由 [Runtime] 自建监督器。启用 Bot 即向监督器 Add，停用即 RemoveAndWait，
// RestartBot 等价于先移除再按最新配置与密钥重新加入。
// 首次到达 Ready 之前的启动失败（缺密钥、定义损坏、文件锁被占等）仅记为 failed 并返回
// suture.ErrDoNotRestart，不拖垮服务端也不无限重试刷日志；运行期错误或 panic 交由 suture 退避重启。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、托管语义与阅读顺序
//   - botruntime.go：[Runtime] 定义、[Options]、[New]、[Runtime.Start]、[Runtime.WaitBotsStopped] 与 [Runtime.Close]
//   - bot_lifecycle.go：suture 服务适配、文件锁、启停与重启编排
//   - bot_instance.go：按最新密钥装配 [botcore.Instance]、子协程 panic 恢复与 LLM 凭据注入配置
//   - bot_status.go：Bot 运行态与失败原因查询聚合
//   - bot_definition.go：Bot 定义校验、读写删与推送热重启
//   - bot_channels.go：外部 MCP 端点与内嵌 Telegram/IRC 通道装配
//   - bot_store.go：`state.db` 中 Bot 定义与期望启停状态的持久化扫描
//   - secret_inject.go：传输边界密钥解析、同源注入与运行日志动态脱敏追踪
//   - state_bundle.go：轻状态包 `.tar.gz` 流式导出与原子目录替换导入
package botruntime
