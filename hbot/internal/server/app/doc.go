// Package app 装配并托管 hbot 服务端进程。
//
// 依赖边界：本包负责把 server/botruntime、server/opsapi、server/config 与 common/localipc、common/opsapi
// 组合为完整服务端进程。本机控制套接字作为独立控制通道置于 suture 托管树之外，待监督树停止、
// 全部 Bot 真正退出并完成运行时关闭后，最后释放套接字与单实例锁；Ops HTTP 接口与各个 Bot 作为平级独立服务
// 由同一 suture/v4 监督器托管。Ops HTTP 接口仅通过 botruntime 管理接口操作 Bot，不直接持有 botcore 实例。
//
// 公开入口包括 [Run]、[RunForeground]、[Pair]、[ControlService]、[ResolveHome]、[SocketPath] 与 [LogPath]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、托管架构与阅读顺序
//   - app.go：宿主入口 [Run]、本机配对路由与前台/服务模式分发
//   - assembly.go：宿主监督树运行编排、Ops HTTP 服务的 suture 适配与错误整理
//   - logs.go：`server.log` 末尾行尾读工具
//   - service.go：基于 kardianos/service 的用户级系统服务托管
//   - service_exit_unix.go：Unix 平台服务异常退出信号发送
//   - service_exit_windows.go：Windows 平台服务异常退出占位实现
package app
