// Package bots 管理 0..N 个 botcore 实例及其单实例文件锁。
//
// [Manager.StartAll] 会继续启动其余 Bot；单个 Bot 启动失败只影响自身。
package bots
