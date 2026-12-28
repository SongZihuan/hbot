// Package llm 提供 botcore 内置的模型通信适配器。
//
// 本包把 OpenAI 兼容接口（Chat Completions / Responses）与 Anthropic Messages
// 封装为 core.Model。适配器只负责线协议序列化与传输，不承担 Agent 循环编排。
// 真实凭据由宿主在 HTTP RoundTripper 边界注入，推理上下文不可见。
//
// NewModel 按 Provider 选择 openai 或 anthropic。OpenAI 适配器默认走
// Chat Completions，也可通过 WireMode 切换到 Responses。工具 JSON Schema
// 会在发出前规范化，以兼容常见 OpenAI 兼容网关。
//
// 推荐阅读顺序：
//  1. doc.go：包职责与阅读顺序
//  2. llm.go：Config 定义与 NewModel 工厂入口
//  3. openai.go：OpenAI 兼容适配器
//  4. anthropic.go：Anthropic Messages 适配器
//  5. schema.go：错误格式化、Schema 规范化与 JSON 辅助函数
package llm
