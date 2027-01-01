# IRC 开发对话通道

开发通道用外部 IRC 服务器与正在运行的 hbot 对话。hbot 只作为客户端连接，不负责拉起或管理 IRC 服务器。该通道与 Telegram 接在同一个 bot 上，共享记忆。

## 单独部署 Ergo

使用 [Ergo](https://github.com/ergochat/ergo)。建议只监听本机，并用 SQLite 保存账号库与持久历史。读取历史需要服务器支持 IRCv3 `chathistory`，例如 Ergo，并打开历史和持久化。

Ergo 默认只把已登录客户端的私聊写入持久库。若希望重启后仍能拉到开发私聊，请启用账号并让客户端 SASL 登录。

最小配置示例（从官方 `default.yaml` 裁剪后按需补全其余默认段）：

```yaml
network:
  name: hbot-dev

server:
  name: irc.localhost
  listeners:
    "127.0.0.1:6667":

datastore:
  path: ircd.db
  autoupgrade: true
  sqlite:
    enabled: true
    database-path: ergo_history.db

accounts:
  registration:
    enabled: true

history:
  enabled: true
  chathistory-maxmessages: 1000
  persistent:
    enabled: true
    direct-messages: mandatory
```

启动示例：

```bash
ergo run --conf ircd.yaml
```

## 配置 hbot

先通过 `hbot ops secret set` 写入密钥（如果服务器需要 PASS 或 SASL 密码）：

```bash
printf '%s' 'your-password' | hbot ops secret set default irc_pass
```

然后在 Bot 定义 YAML 里打开 `irc` 段并用 `${secret.名称}` 引用密钥，再通过 `hbot ops bot push` 写入数据库：

```yaml
id: default
llm:
  provider: openai
  model: gpt-4o-mini
  api_key: ${secret.openai_key}
irc:
  enabled: true
  addr: 127.0.0.1:6667
  nick: hbot
  tls: false
  token: ${secret.irc_pass}
```

```bash
hbot ops bot push default default.yaml
hbot ops bot start default
```

省略 `irc.token` 时，hbot 按无密码连接，不回退到默认密钥名。

## 连接开发频道

`hbot` 不再内置聊天命令行客户端。请用任意标准 IRC 客户端连接 Ergo 开发频道，直接向目标 bot 的昵称（例如上文配置的 `hbot`）发送私聊消息。若需要读取持久历史，请使用支持 IRCv3 `chathistory` 的客户端并启用 SASL 登录。

## 用 IRC 客户端和 Bot 对话

以 [WeeChat](https://weechat.org/) 为例，连接本机开发 Ergo 并与上文配置的 `hbot` 私聊时，注意以下约束：

- 本机开发 Ergo 未开启 TLS，添加服务器时需使用 `-notls`（或将 `tls` 设为 `off`）。
- 使用 SASL `PLAIN` 机制登录，密码为开发环境共享密码（下方命令中以 `<DEV_PASSWORD>` 作为占位符，请替换为实际值，不要提交真实密码）。
- 客户端昵称（nicks）要与 SASL 账号名一致，且不能与 Bot 的昵称（例如 `hbot`）相同。

在 WeeChat 中依次执行以下命令完成配置与连接（假设开发账号与昵称为 `dev`，Bot 昵称为 `hbot`）：

```text
/server add hbot-dev 127.0.0.1/6667 -notls
/set irc.server.hbot-dev.nicks "dev"
/set irc.server.hbot-dev.sasl_mechanism plain
/set irc.server.hbot-dev.sasl_username "dev"
/set irc.server.hbot-dev.sasl_password "<DEV_PASSWORD>"
/connect hbot-dev
```

连接成功后，向 Bot 发送私聊消息：

```text
/query hbot
你好，请介绍一下你自己。
```

也可以直接用 `/msg` 发送单条私聊：

```text
/msg hbot 你好，请介绍一下你自己。
```
