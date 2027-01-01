// Package localipc 提供基于 Unix 域套接字的本地 HTTP 控制服务端、客户端与单实例文件锁。
//
// 供 `hbot server` 实现单实例互斥与本机控制面操作（如签发一次性配对码）。
package localipc
