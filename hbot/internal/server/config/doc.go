// Package config 加载并校验宿主 config.yaml 与独立 Bot 定义。
//
// 底座项包括 home_dir 与 server.ops_addr。每个 Bot 的定义默认放在
// home_dir/bot.d/<bot_id>.yaml。旧版把 bots 写在 config.yaml 里的配置
// 仍可加载。单个 Bot 文件损坏只记入 [Config.BotErrors]，不阻止启动。
//
// [WriteBotConfig] 原子写入 bot.d 定义；[ParseBotYAML] 供远程 push 在落盘前校验。
package config
