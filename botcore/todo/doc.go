// Package todo 管理统一持久化待办队列、外部观察入队与内置单领域 todo__* 工具集。
//
// 本包仅依赖 common/llm、common/store 两个契约包与 Go 标准库，不依赖其他领域包或根包。
// 跨领域的 todo__defer 调度与待办关闭后取消关联 cron 的操作由上层协调层处理。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - todo.go：[Service]、[New]、入队、查询与推迟状态转换辅助
//   - tools.go：内置 todo__* 工具名常量、工具说明与调用分发
package todo
