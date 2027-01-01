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

在 `~/.hbot/bot.d/default.yaml` 里给目标 bot 打开 `irc` 段：

```yaml
id: default
irc:
  enabled: true
  addr: 127.0.0.1:6667
  nick: hbot
  tls: false
  secret_scope: irc
```

密码不要写进配置文件。若服务器需要 PASS 或 SASL 密码：

```bash
printf '%s' 'your-password' | hbot ops secret set default irc
```

未写入密钥时，hbot 按无密码连接。

## 连接开发频道

`hbot` 不再内置聊天命令行客户端。请用任意标准 IRC 客户端连接 Ergo 开发频道，直接向目标 bot 的昵称（例如上文配置的 `hbot`）发送私聊消息。若需要读取持久历史，请使用支持 IRCv3 `chathistory` 的客户端并启用 SASL 登录。
