// Package app 装配 hbot 服务端：配置、密钥库与 0..N 个 Bot 实例。
//
// [App.Start] 逐个初始化配置中的 Bot。单个 Bot 缺密钥、渠道校验失败
// 或其他初始化错误时，只把该 Bot 记为 failed 并保留原因，不中断
// Server、Ops 控制面或其他正常 Bot。bots 列表为空时 Start 仍成功。
//
// [App.RestartBot] 只重建指定 Bot：先停止旧实例，再按当前配置和最新密钥启动。
//
// [App.PushBot] 校验后原子写入 bot.d 并只热重启该 Bot。[App.GetBot] 返回
// 当前定义，不含密钥值。[App.DeleteBot] 停止 Bot 并删除定义，保留运行时状态目录。
package app
