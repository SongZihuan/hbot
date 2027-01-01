// Package job 负责工具前后台超时执行、并发上限控制、重启中断恢复、突发思考处理、
// 内置 job__* 工具集与内存回退存储。
//
// 本包仅依赖 common/llm、common/store 两个契约包与 Go 标准库，不依赖其他领域包或根包。
// 任务状态变化经 [Options.RunLog] 写出，完成或中断事件写入待办后经 [Options.Wake] 回调同步唤醒上层主循环，
// 不回头读取 todo。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - job.go：[Manager]、[Options]、[ExecInput]、[ExecOutcome]、[New]、恢复与关闭
//   - lifecycle.go：前台转后台竞态协调、后台任务启动、终态落盘与失败补救
//   - urgent.go：禁止转后台时的取消不等待、突发信号检测与跳过结果
//   - timeout.go：调用级超时覆盖参数的解析、校验与剥离
//   - tools.go：内置 job__* 工具名常量、工具说明、回执/通知格式与调用分发
//   - mem_store.go：[MemStore] 内存回退实现
package job
