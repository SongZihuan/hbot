// Package timeline 负责单一连续时间线的上下文组装、落盘提交与滚动摘要压缩。
//
// 本包仅依赖 common/llm、common/store 两个契约包与 Go 标准库，不依赖其他领域包或根包。
// 记忆快照由上层读取后通过 [BuildInput.MemorySnapshot] 传入，本包不持有记忆服务。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - timeline.go：[Manager]、[New]、[Manager.Build]、[Manager.CommitThink] 与 [Manager.AppendToolResult]
//   - prompt.go：内核协作协议提示与待办临时视图格式化
//   - compact.go：活跃时间线滚动摘要压缩
package timeline
