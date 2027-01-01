// Package botruntime 管理 0..N 个 botcore 实例、密钥库、单实例文件锁与轻状态包迁移。
//
// 统一使用 [Runtime.Start] 与 [Runtime.Close] 管理生命周期。单个 Bot 缺密钥、
// 渠道校验失败或其他初始化错误时，只把该 Bot 记为 failed 并保留原因，
// 不中断 Server、Ops 控制面或其他正常 Bot。
package botruntime
