// Package llm 提供 botcore 内置的模型通信适配器与带外护栏。
//
// 本包把 OpenAI 兼容接口（Chat Completions / Responses）与 Anthropic Messages
// 实现为 [engine.Model] 端口，不依赖其他外部适配器包或 contract。
// 线协议修复（如 tool_call 与 tool_result 邻接补齐）以及带外限流、Token 窗口预算
// 与瞬时错误重试均在本包内闭环完成。
//
// 真实凭据由宿主通过 [AuthInjector] 在 HTTP RoundTripper 边界注入，推理上下文不可见。
// [NewModel] 按 [Config.Provider] 选择 openai 或 anthropic；[OpenAIAdapter] 默认走
// Chat Completions，也可通过 [Config.WireMode] 切换到 Responses。
// 工具 JSON Schema 会在发出前规范化，以兼容常见 OpenAI 兼容网关。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - llm.go：[AuthInjector]、[Config] 与 [NewModel] 工厂入口
//   - guard.go：[WithGuard] 带外限流/预算/重试装饰器与 [sanitizeMessages] 协议修复
//   - openai.go：[OpenAIAdapter]
//   - anthropic.go：[AnthropicAdapter]
//   - schema.go：错误格式化、Schema 规范化与 JSON 辅助函数
package llm
