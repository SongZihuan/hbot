// Package cron 负责持久化定时唤醒的后台调度协程、内置 cron__* 工具集与内存回退存储。
//
// 本包仅依赖 common/llm、common/store 两个契约包与 Go 标准库，不依赖其他领域包或根包。
// 定时协程只负责在到点时调用 [storecontract.CronStore.FireDueCrons]、记录触发事件并通过 [Options.Wake] 回调同步通知上层唤醒，
// 不回头读取 todo。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - cron.go：[Manager]、[Options]、[New]、后台调度循环 [Manager.Run] 与调度/取消方法
//   - schedule.go：[DeferInput]、[DeferCronID]、时间解析与观察构造辅助
//   - tools.go：内置 cron__* 工具名常量、工具说明与调用分发
//   - mem_store.go：[MemStore] 内存回退实现
package cron
