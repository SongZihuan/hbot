// Package mcpclient 是 botcore 的纯双管 MCP 客户端引擎。
//
// 本包管理 embedded / stdio / HTTP 端点连接，实现 [engine.EventSource] 与 [engine.Toolset]，
// 负责工具发现与调用，以及 SEP-3415 Events 的轮询、推送拦截和入队。
// [Hub] 直接复用 [engine] 导出的值类型、[engine.CursorReader] 与哨兵错误，
// 不依赖其他外部适配器包。
//
// 工具名会按 endpointID__toolName 限定，避免多端点重名；标准 MCP Server
// 若不支持 SEP-3415，事件监视会降级跳过，不影响工具调用。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - mcp.go：[Hub] 总控、配置类型、启动关闭与 [engine.EventSource] 实现
//   - registry.go：[CapabilityRegistry] 跨端点工具限定名注册表
//   - endpoint.go：单端点连接、传输与事件监视
//   - tools.go：工具拉取、调用与 [engine.Toolset] 实现
//   - events.go、intercept.go：SEP-3415 方法注册与推送拦截
package mcpclient
