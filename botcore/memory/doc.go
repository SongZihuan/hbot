// Package memory 管理单一主体 Bot 的长期记忆上下文快照与内置 memory__* 工具集。
//
// 本包仅依赖 common/llm、common/store 两个契约包与 Go 标准库，不依赖其他领域包或根包。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - memory.go：[Service]、[New] 与上下文快照组装
//   - tools.go：内置 memory__* 工具名常量、工具说明与调用分发
package memory
