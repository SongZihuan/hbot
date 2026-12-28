// Package mcpclient 是 botcore 的纯双管 MCP 客户端引擎。
//
// 本包管理 embedded / stdio / HTTP 端点连接，负责工具发现与调用，以及
// SEP-3415 Events 的轮询、推送拦截和入队。[Hub] 把多端点能力汇总给内核。
//
// 工具名会按 endpointID__toolName 限定，避免多端点重名。标准 MCP Server
// 若不支持 SEP-3415，事件监视会降级跳过，不影响工具调用。
// HTTP 端点的凭据由
// [github.com/SongZihuan/hbot/botcore/internal/core.HTTPAuthInjector]
// 在 RoundTripper 边界注入。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - mcp.go：[Hub] 总控、启动关闭与事件通道
//   - endpoint.go：单端点连接、传输与事件监视
//   - tools.go：工具拉取与调用
//   - events.go、intercept.go：SEP-3415 方法注册与推送拦截
package mcpclient
