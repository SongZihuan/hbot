// Package config 加载并校验宿主 config.yaml 与独立 Bot 定义。
//
// 底座配置 `config.yaml` 仅保留 home_dir 与 server.ops_addr（默认监听 127.0.0.1:8788，可改为其他地址）。
// Bot 定义持久化在各个 Bot 的 `state.db` 中；本包负责 YAML 严格解析、字段校验、
// `${secret.名称}` 模板引用提取/替换与密钥库主密钥加载。
package config
