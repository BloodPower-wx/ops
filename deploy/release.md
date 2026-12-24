# Linux 构建和启动

在目标 Linux 上运行 `uname -m`。`x86_64` 选 `amd64`，`aarch64` 选 `arm64`。

构建机需要 Go 1.26 或更高版本、Node.js 20.19+（20.x）或 22.12+，以及 npm。在开发机上从源码目录运行以下命令。脚本在独立目录按锁文件安装前端依赖，构建页面，再把页面和 Go 程序打成一个静态 Linux 二进制。

```bash
bash deploy/build-release.sh arm64 /tmp/jar-ops-release
```

把生成的 `jar-ops-linux-arm64.tar.gz` 传到目标机。首次启动时解压并创建本地配置。请用运行 JAR 的非 root 账号操作。

```bash
tar -xzf jar-ops-linux-arm64.tar.gz
cd jar-ops-linux-arm64
umask 077
cp -n config.example.yaml config.yaml
chmod 600 config.yaml
# 在 config.yaml 的 server.password 填写管理员密码后执行
./ops.sh start
```

将密码填在 `password: '…'` 的单引号内。密码本身含有单引号时，在 YAML 中用两个单引号表示。明文配置文件包含可直接登录的密码，请保持 `0600` 权限，并将真实配置留在部署机上。

修改密码或端口后用 `./ops.sh restart` 加载新配置，重启会使现有面板会话失效。

在同一目录用 `./ops.sh status` 查看面板进程状态，用 `./ops.sh stop` 关闭。面板在后台运行，日志写到 `jar-ops.log`。如果旧面板是在终端前台启动的，先用原终端关闭，再交给脚本管理。

通用启停脚本随二进制发布。启动时面板会在 SQLite 所在目录下创建私有的 `.jar-ops-runtime` 目录并放入脚本。目标机需要 Bash、Java 和 `flock`。

新增应用时填写应用目录，配置文件放在应用目录的 `config/`。面板先找根目录的 JAR，根目录没有时再找 `lib/`。有多个候选文件时，在 `config/.env` 中填写相对路径，例如 `APP_JAR=lib/orders-api.jar`。日志路径可以留空，默认读取应用目录下的 `logs/<JAR 文件名去掉 .jar>.log`。也可在日志路径设置中修改读取路径。 [日志路径和每天归档](README.md)

新增业务组时可选顺序启动或同时启动。已有组通过「组设置」调整模式和应用顺序。整组停止采用倒序，整组重启先停止再启动。依赖项的 `config/.env` 可配置 `HEALTHCHECK_URL`，使顺序启动等待应用就绪。

在内置管理的应用行点「配置」进入启动配置页，可编辑 JVM 和应用参数。每行一个参数，应用参数示例为 `--server.port=8080`。参数保存在 SQLite，下次启动或重启才生效。手工启停内置管理的应用时，用当前面板安装的脚本并传入 `--app-dir <应用目录>`，以便共用应用锁、PID 文件和日志路径。直接从命令行启动使用脚本和 `.env` 中的参数。

## 本机 JAR 上传与恢复

在内置管理应用的「项目文件」点击「上传 JAR」，默认覆盖内置脚本当前使用的 JAR。目标目录需允许面板账号写入，覆盖时该账号还需有权限保留原文件的属主、属组和权限。尽量用运行 JAR 的非 root 账号运行面板。上传期间需为目标临时文件、原文件备份和至少 64 MiB 余量预留空间。备份目录已存在上一版时，发布前还需暂存即将成为上一版的文件。

单文件默认 200 MiB，可在 `config.yaml` 的 `server.max_upload_bytes` 设置 1 MiB 到 2 GiB 之间的字节数。如果使用反向代理，请允许比单文件上限多 1 MiB 的请求体。替换后由操作者决定何时重启。上传结果页的「立即重启」会在应用锁内核对本次上传的路径和 SHA-256。如果另一位操作者已经替换文件或变更启动路径，旧弹窗提交的任务会在停止应用前失败。此时请打开项目文件核对当前版本。执行面板操作时，请用同一套通用启停脚本，直接在服务器写入 JAR 或修改 `APP_JAR` 的操作需要与面板操作错开。

在应用列表「JAR 版本」列点击「历史版本」，或在「项目文件」点击「恢复上一版 JAR」恢复最近一版。历史版本会保留最近 20 个被替换的 JAR（命名形如 `cnt-auth-api.jar20261224152130`，通过 `GET /api/services/{id}/jar/backups` 查询），「还原此版本」在请求中携带备份 `id` 与 `sha256` 提交到 `/jar/restore`。面板在停应用之前校验备份并暂存文件，用内置脚本的应用锁串行执行校验、停止、原子替换和启动。被替换的当前 JAR 也会自动存为一个新的历史版本，可再次还原切换。确认后页面留在原地并在底部「运行现场」展示实时日志和步骤进度，记录同时写入「操作记录」。如果恢复后的启动失败，已恢复的 JAR 留在启动路径，可通过底部运行现场、操作记录和应用日志排查。

将数据库同级的 `jar-backups/` 与数据库一起按敏感数据备份。每个目标路径对应一个 `<哈希>` 目录：`previous.json` 记录相对路径、大小、摘要和备份时间，`previous.jar` 是上一版，`versions/<id>/` 下保留最近 20 个历史版本（通过硬链接共享文件内容，不是 `原名.jar时间` 命名的文件；单个历史目录元数据损坏会被跳过，不影响后续上传与还原）。历史版本上限为 20 个，请留意该磁盘剩余容量。面板无法确认启动路径或应用状态时，可核对进程后按以下顺序手动恢复。

1. 在面板停止对应应用，确认进程已退出。
2. 核对备份的 `previous.json`，将 `previous.jar` 复制回对应应用目录下的原路径。复制到已有目标时保留目标权限。目标已不存在时，按部署账号恢复原属主、属组和权限。
3. 从面板启动应用并核对启动日志。

如果面板异常退出，先核对「操作记录」、运行中的进程和磁盘版本。确认上传或恢复任务已结束后，可删除应用目录中遗留的 `.jarops-upload-*.tmp`。如果某个版本留在 `.jarops-backup-*`，先按其中的 `previous.json` 核对版本。

## 从旧版升级

停止旧面板后备份 `server.db_path` 对应的 SQLite 文件和同级的 `config-backups/`、`jar-backups/`、`nginx-backups/`，再替换面板二进制。启动时会将数据库升级到 v6。v4 增加操作记录，v5 增加中间件监测，v6 保存面板上次确认启动的 JAR 版本。已有组默认按原顺序逐个启动，旧应用保留原来的管理方式。需要回滚时，用旧版二进制和升级前的数据库备份。

先选一个测试组。确认项目的 JAR 及 `config/` 适用于通用脚本，在旧应用行点“切换为内置管理”。面板会检查两种方式的状态，运行中的应用需要核对到同一个 PID 才能接管。切换后先核对状态和日志，再在合适的时间测试下一次启停。

## 在页面上更新面板

用 `ops.sh start` 启动的 Linux 面板可以在侧栏账号区的「面板更新」里上传与本机架构一致的 `jar-ops-linux-<arch>.tar.gz` 发布包。面板只读取包里的 `jar-ops` 程序，核对是当前架构的 Linux 程序后，先把当前程序备份为同目录的 `jar-ops.previous`，再替换为新程序；`config.yaml`、数据目录和同目录其它文件不会被改动。

替换完成后点「立即重启」，面板会调用同目录的 `./ops.sh restart` 重启并退出当前登录会话。如果面板不是通过 `ops.sh` 启动的，页面只完成替换并提示手动重启。安装目录需要允许运行面板的账号写入；上传大小上限与 `server.max_upload_bytes` 相同。上一版程序保留在 `jar-ops.previous`，可在同一窗口点「恢复上一版」换回，换回后同样需要重启生效。

发布包版本号通过 `deploy/build-release.sh` 构建时写入二进制，页面上显示为当前版本。

## Nginx 配置管理权限

在 `config.yaml` 加 `nginx.enabled: true` 后，面板会按需探测 nginx 二进制、主配置和重启方式。路径不固定时再填 `nginx.bin`、`nginx.conf`、`nginx.service`，见 [`config.example.yaml`](../config.example.yaml)。

- 以 root 运行面板（`./ops.sh start` 用 root 执行）时，通常可以直接写 `/etc/nginx` 并执行 `nginx -t`、`nginx -s reload`、`systemctl restart nginx`。页面顶部会显示「配置目录可写」；如果处于只读挂载或受限容器，会显示不可写及具体原因。
- 以普通账号运行时，需要该账号能写主配置所在目录（写入是「同目录临时文件 + rename」，目录可写即可，不要求原文件可写），且覆盖文件时 chown 能保留原属主和属组；无法保留属主时会在替换前报错中止，避免静默改变文件属主。执行 `nginx` 与 `systemctl restart` 也需相应权限，可用 ACL 或 sudoers 放行，例如只允许 `nginx -t`、`nginx -s reload` 和 `systemctl restart nginx`。
- 自编译或装在非标准位置的 nginx（如 `/usr/local/nginx`、宝塔、OpenResty），若 `PATH` 中没有 nginx 且 `--conf-path` 探测不到，请显式填写 `bin` 和 `conf`。非 systemd 环境会自动退化为 `nginx -s quit` 并等待旧进程退出后重新启动（等待超时则不启动新进程并提示手动处理）。
- 可编辑文件范围为配置目录下的 `.conf` 文件、主配置本身、`sites-available/*` 和 `sites-enabled/*` 条目；解析后位于配置目录内的软链接（如 Debian/Ubuntu 的 `sites-enabled`）允许编辑并写入其真实目标文件，指向配置目录外的软链接拒绝访问。
- 历史版本保存在数据库同级的 `nginx-backups/`（目录权限 `0700`），包含配置原文，请与数据库一起按敏感数据备份。

## 访问面板

面板默认监听 `127.0.0.1:8080`。如果面板运行在远程测试机，可以从开发机建立 SSH 转发，然后打开 `http://127.0.0.1:8080`。

```bash
ssh -N -L 8080:127.0.0.1:8080 ops@linux-test.example
```

如果通过 HTTPS 反向代理访问，在 `config.yaml` 的 `server` 下设置 `public_origin: https://ops.example`。填写浏览器地址栏中的协议、域名和非默认端口。代理向面板转发 HTTP 即可，面板以配置的 HTTPS 地址核对写请求并签发安全 Cookie。

同时把代理地址写进 `server.trusted_proxies`，否则面板看到的客户端都是代理自己的地址，登录失败限速会把所有访问者算进同一个计数桶，一个人输错密码就会让其他人一起被暂时拒绝。代理需要转发真实来源头：

```nginx
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
proxy_set_header X-Real-IP $remote_addr;
```

面板只在直连方属于 `trusted_proxies` 时才读取这两个头，并按从右往左第一个不属于受信网段的地址计数，所以客户端自己伪造左侧的 `X-Forwarded-For` 不会换到新的计数桶。直接用 SSH 端口转发访问时不要配置该项。

接入前按清单核对服务目录、日志路径和健康检查。 [首批 JAR 接入清单](service-onboarding.md)
