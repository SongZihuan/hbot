# IRC 开发对话通道

开发通道用外部 IRC 服务器与正在运行的 hbot 对话。hbot 只作为客户端连接，不负责拉起或管理 IRC 服务器。该通道与 Telegram 接在同一个 bot 上，共享记忆。

## 单独部署 Ergo

使用 [Ergo](https://github.com/ergochat/ergo)。建议只监听本机，并用 SQLite 保存账号库与持久历史。`hbot chat send` 和 `tail --follow` 只使用标准 IRC。读取历史需要服务器支持 IRCv3 `chathistory`，例如 Ergo，并打开历史和持久化。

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

在 `~/.hbot/config.yaml` 里给目标 bot 打开 `irc` 段：

```yaml
bots:
  - id: default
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

## 用命令行测试

`hbot chat` 是独立的薄 IRC 客户端：用 `--user` 作为昵称连接，向 bot 发私聊。发送、`--wait` 和 `tail --follow` 只依赖标准 IRC。若服务器确认 `draft/chathistory`，`tail` 会读取历史；否则在 stderr 提示无法读历史，普通 `tail` 以 0 退出，`--follow` 只输出之后的实时消息。服务器地址和密码从客户端配置或参数读取，命令不会打印密码。

```bash
hbot chat send --user alice --to hbot --wait 30s "你好"
hbot chat tail --user alice --follow
hbot chat send --user alice --json "再问一句"
```

客户端配置可写在 `~/.hbot/client.yaml`：

```yaml
irc:
  addr: 127.0.0.1:6667
  nick: hbot
  tls: false
```

也可用 `--addr`、`--password`、`--tls` 覆盖。
