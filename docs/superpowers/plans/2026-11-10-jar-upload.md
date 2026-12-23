# JAR 上传交付清单

> 实现行为见 [`specs/2026-11-10-jar-upload.md`](../specs/2026-11-10-jar-upload.md)。下方记录工作区验证和 Linux 容器验收结果。

**对应设计**　[本机 JAR 上传与原子替换](../specs/2026-11-10-jar-upload.md)

**范围**　内置管理应用的本机 JAR 上传/替换；不含远端主机、版本列表和自动重启。

**部署前提**　目标机面板账号需能写入应用目录和备份目录。磁盘需容纳上传临时文件及备份，并预留 64 MiB。

---

## 后端

- [x] `server.max_upload_bytes` 配置项：默认 209715200，范围 1 MiB – 2 GiB，`Config.Validate` 校验并补 `config.example.yaml` 注释。
- [x] `GET /api/services/{id}/jar`：返回当前 JAR 的相对路径、大小、修改时间和上一版备份元数据；脚本管理返回 409，解析不到 JAR 返回 404。
- [x] `POST /api/services/{id}/jar`：`multipart/form-data` 单文件字段 `file`，可选 `path`，注册到 `NewHandler` 并加会话校验。
- [x] 路径解析复用 `openAppFile` 的逐层 `openat` + `O_NOFOLLOW` 规则，拒绝绝对路径、`..`、`.env*`、符号链接、硬链接和特殊文件；只接受 `.jar`。
- [x] 用 `reserveService` 占用应用，进行中任务返回 409；全局上传信号量上限 2，满时 409。
- [x] 在目标目录创建 `.jarops-upload-<随机>.tmp`（0600，`O_EXCL|O_NOFOLLOW`），流式写入 + SHA-256 + 计数，失败路径统一删除临时文件。
- [x] 大小控制：`Content-Length` 预检、`MaxBytesReader` 兜底、`io.LimitedReader` 精确计数，超限 413。
- [x] 内容校验：`PK\x03\x04` 魔数 + `archive/zip` 可打开 + 可读取 `META-INF/MANIFEST.MF`。限制 ZIP 中央目录和清单大小，不通过返回 422。
- [x] `Statfs` 剩余空间检查（文件大小 + 64 MiB），不足返回 507。
- [x] 覆盖前把原 JAR 备份到 `<db_path 目录>/jar-backups/<sha256(应用目录+NUL+相对路径)>/previous.jar`，同目录写 `previous.json`；备份失败不替换。
- [x] 写完 `fchown`/`fchmod`：覆盖保留原属主与权限，新建继承父目录属主、0640；权限不足时返回可读错误。
- [x] 替换前重读目标比对 inode、设备、大小、修改时间，变化返回 412；替换用 `renameat` 并 `fsync` 父目录。
- [x] 响应包含 `path`、`size`、`sha256`、`replaced`、`backup`、`restartRequired`、`canRestart`，错误统一 `{ error }`。
- [x] 不改变 SQLite schema，沿用当前工作区的 `user_version=5`。原计划中的 v3 已因操作记录和中间件监测迁移而过时。

## 前端

- [x] `web/src/JarUploadDialog.vue`：当前 JAR 信息、文件选择、目标路径输入、XHR 进度、成功摘要与「立即重启 / 稍后」。
- [x] `FilesPage.vue` 页头加「上传 JAR」按钮：内置管理才可用，脚本管理和任务进行中置灰并给出原因。
- [x] 成功后刷新当前展开目录的条目。覆盖当前启动 JAR 时提示「JAR 已替换，重启后生效，面板未自动重启」。
- [x] 「立即重启」复用 `App.vue` 的 `runAction` 与任务轮询。上传前后启动路径都指向目标路径时才允许直接重启。
- [x] 上传中关闭对话框或离开页面二次确认；失败保留已选文件可重试。
- [x] 补充样式，沿用现有 `button`、`notice`、`dialog` 类名，不引入新组件库。

## 测试

- [x] `internal/web/jar_upload_test.go`：新建、覆盖、413、422、400 路径与符号链接、409 忙碌与脚本管理、412 并发改动、400 多个文件部分。
- [x] 覆盖场景断言备份内容、属主与权限，以及失败后旧 JAR 和临时文件的状态。
- [x] `web/test/jar-upload.test.js`：按钮可见性、默认目标路径、进度文案、成功结果与重启按钮。
- [x] `go test ./...` 与 `cd web && node --test` 在开发机通过。
- [x] `cd web && npm run build` 重新生成 `internal/web/dist` 并随二进制嵌入。

## 文档

- [x] 实现完成后把设计稿改写为「已实现行为」，补实际错误码、启动路径保护和异常退出边界。
- [x] 根 `README.md` 的功能列表加入 JAR 上传，删掉「JAR 上传不在首期」的表述。
- [x] `deploy/release.md` 补备份说明：`jar-backups/` 与数据库一起按敏感数据备份，人工恢复步骤为「停应用 → 复制 `previous.jar` → 启动」。
- [x] 交付清单勾完后回填验收记录（版本、日期、执行人）。

## 部署前验证

- [x] 在测试 Linux 上用真实 Spring Boot JAR 走「上传 → 重启 → 启动日志显示新版本」。
- [x] 上传 300 MiB 以上 JAR，观察进度和面板内存，验证目标应用的启停互斥及其他应用的启停。
- [x] 面板账号对应用目录无写权限时的提示能指向权限问题。
- [x] 覆盖上传后确认运行中的进程 PID 未变，重启后加载新 JAR。
- [x] 确认残留 `.jarops-upload-*.tmp` 不影响脚本的 JAR 检测，部署文档说明手动清理方法。

## 验收记录

- 日期 2026-11-18，执行人 Codex。验收版本为基于 `bceb6c4` 的工作区构建，前端包版本 0.1.0。
- 开发机通过 `go test ./...`、`go test -race ./...`、`go vet ./...`、79 项前端测试、生产构建和两个 shell 冒烟测试。Linux amd64 与 arm64 静态二进制交叉构建成功。
- Linux arm64 容器以非 root 账号运行，JDK 17 和 Spring Boot 3.3.7。JAR 上传接口测试、ZIP64 检查和现有 Java 集成测试通过。
- Chrome 上传 344647856 字节（约 328.7 MiB）的新版，观察到中途进度和 Esc 关闭确认。页面保留校验失败时的已选文件，成功后更新展开目录、展示摘要及备份状态。新文件和备份的完整 SHA-256 与两份原始测试包一致。
- 限速上传期间，目标应用的重启请求返回 409，另一应用成功启动和停止。在浏览器上传这次运行中，面板 `VmHWM` 从 19504 KiB 到 20104 KiB。
- 覆盖时原 JVM 的 PID 保持不变。点击「立即重启」后操作记录成功，启动日志显示新版本。再按部署文档停止、复制 `previous.jar` 和启动，日志显示恢复的上一版。
- 不可写目录返回 500 并提示运行账号写权限，低空间卷返回 507。测试容器启动前预置的 `.tmp` 未进入候选 JAR，内置脚本的冒烟测试也覆盖该场景。

实际部署机的应用目录权限、磁盘余量和代理请求限制仍需按目标环境核对。

## 网页恢复补充验收

- [x] 2026-11-18 从「项目文件」确认恢复当前启动路径的上一版。校验路径、文件大小和 SHA-256 后，持有内置脚本应用锁停止应用、原子替换并启动。
- [x] 覆盖后保留被替换的版本和目标权限。备份发生变化、外部启停持锁或停止失败时，后续步骤终止。启动失败时，已恢复文件仍在原路径。
- [x] 非 root Linux 容器中，先安装会退出的新 JAR，再通过 Chrome 恢复旧 JAR 并确认启动。核对了两个版本的 SHA-256、安装权限和 SQLite 中持久化的四个步骤。
