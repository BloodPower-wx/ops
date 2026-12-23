# 应用日志

日志中心的每个窗格显示面板实际读取的文件路径。日志文件不存在、路径指向目录或账号无读取权限时，该窗格显示对应提示，其他窗格不受影响。可在窗格标题栏点「日志路径」填入应用实际写入的文件；内置管理的应用也可以点「使用默认路径」，按当前 JAR 名识别应用目录里的 `logs/<JAR 文件名去掉 .jar>.log`。新登记的内置应用可以直接将日志路径留空。

## 每天归档

1. 在应用的 `config/.env` 设置 `LOG_ROTATION_MODE=external`，交由 Linux 的 `logrotate` 轮转。
2. 以 `logrotate.example.conf` 为模板，替换实际日志路径和轮转标记路径。把标记路径同时填到该应用的「日志路径」表单中。确保 `logrotate` 可以写入标记所在目录。
3. 按服务器时区，每天过午夜后运行一次 `logrotate`。样例的 `daily` 设置每天轮转，`rotate 14` 保留最近 14 份归档，可改成 `rotate 7` 或 `rotate 30`。空日志会跳过轮转，正在写入的文件另计。

保留样例中的 `dateext`、`dateformat -%Y-%m-%d`、`dateyesterday` 和 `compress`，面板会识别 `app.log-YYYY-MM-DD.gz`。样例采用 `copytruncate`，复制与截断之间可能漏掉少量新输出。
