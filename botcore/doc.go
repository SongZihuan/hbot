// Package botcore 是可嵌入的单一主体（Single Mind）Bot 微内核。
//
// 本包对外只暴露根包类型与构造入口，内部由 core、llm、mcp、state 协作完成
// 事件接入、推理循环、工具调用与运行期状态持久化。
//
// 宿主通过 [New] 装配 [Instance]，再调用 [Instance.Start]、[Instance.Run]
// 或 [Instance.HandleEvent] 驱动生命周期。[Instance.Close] 负责关闭 MCP 会话与状态库。
//
// 公开配置见 [Config]，可选装配项见 [Option]。MCP 端点、Hook、Routine 与分流策略
// 通过 types.go 中的别名与常量对外暴露，避免宿主直接依赖 internal 包。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - botcore.go：[Instance] 定义、构造函数与主流程入口
//   - config.go：[Config] 装配配置与默认值校验
//   - options.go：[Option] 端点、分流器与日志等可选依赖
//   - types.go：公开类型别名、常量与哨兵错误
package botcore
