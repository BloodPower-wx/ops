# JAR 运维面板首期实施计划

> **已被取代。** 本计划描述的是整改前的形态，现行设计见
> [`../specs/2026-11-10-jar-ops-overhaul.md`](../specs/2026-11-10-jar-ops-overhaul.md)，
> 交付状态见 [`2026-11-10-jar-ops-overhaul.md`](2026-11-10-jar-ops-overhaul.md)。
> 以下条目已经不再成立，读本文时请以新文档为准：
>
> - 「单服务日志窗口」和「日志抽屉」的交互已经删除，日志现在只有独立页面 `/logs?app=id&app=id`（一条 SSE 连接最多四个应用）。
> - 「第二期单独做配置编辑」不再成立：启动参数页（`/apps/:id/settings`）和项目文件页（`/apps/:id/files`）在本轮已经实现，配置文件支持编辑、审阅差异、确认写入、版本冲突与上一版恢复。当前代码已支持本机 JAR 上传与原子替换，上一版可从项目文件页恢复并启动。详见 [JAR 上传交付清单](2026-11-10-jar-upload.md)。
> - 「文件分工」表里列出的 `web/src/LogPanel.vue` 已经从仓库删除；页面拆成 `App.vue`、`LogsPage.vue`、`FilesPage.vue`、`LaunchArgsPanel.vue`。
> - 第 3 天「接入日志窗口」描述的单服务日志接口 `GET /api/services/{id}/logs` 仍然保留，但页面不再使用它。
> - 下文未完成的部署验收项仍然有效，已合并进新计划。

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**目标**　先让一台 Linux 上的一组 JAR 可以从网页登记、单独或整组启停、重启、查看状态，以及看实时和按天归档的日志。

**架构**　面板与 JAR 部署在同一台 Linux。Go 后端从 SQLite 读取网页维护的分组和服务清单，按登记的路径调用项目自己的 `app.sh` 并读取本地日志文件。YAML 只保存监听地址、管理员密码哈希和数据库路径。Vue 构建产物嵌入 Go 程序，页面和接口使用同一个地址。

**技术栈**　Go、Vue 3、Vite、SQLite、YAML、SSE、Bash、logrotate。

---

## 首期范围

- 一个管理员账号。页面显示业务组和各服务，提供单项和整组操作，以及单服务日志窗口。实时日志持续刷新，历史日志按日期查看。
- 页面支持添加和删除业务组、服务；服务目录由 `app.sh` 路径确定，JAR 继续由原项目的 `APP_JAR` 或目录约定确定。分组、脚本路径、日志路径和组内顺序存入 SQLite。
- 每个 JAR 单独归档。按服务器时区在每天零点附近执行，用前一天的日期命名并压缩。归档保留上限由部署配置显式指定。
- 第二期单独做配置编辑、JAR 上传、发布和回滚。多主机管理有实际需求后再排期。
- 预计 **5～6 个工作日**。以有一台测试 Linux、能安全重启一组 JAR、各项目使用同类脚本为前提。

## 文件分工

| 路径 | 职责 |
| --- | --- |
| `app.sh`、`tests/app-smoke.sh` | 保留现有命令入口，验证进程身份、失败处理和已有 PID 文件兼容性 |
| `go.mod`、`main.go`、`config.example.yaml` | 程序入口、服务端配置和静态页面服务 |
| `internal/ops/config.go`、`internal/ops/store.go`、`internal/ops/runner.go`、`internal/ops/jobs.go` | 配置校验、SQLite 清单、调用脚本、执行单项或整组操作 |
| `internal/web/handler.go`、`internal/web/auth.go`、`internal/web/logs.go` | HTTP 接口、组/服务登记、管理员登录、日志流和历史日志 |
| `web/package.json`、`web/src/App.vue`、`web/src/LogPanel.vue` | 前端依赖、组和服务登记及操作、日志窗口 |
| `deploy/logrotate.example.conf` | 每日归档的部署样例 |

## 第 1 天 · 环境与脚本

- [x] **准备开发机。** 已安装适用于 Apple 芯片的 Go，`go version` 已确认；工作区现有 Git 元数据。
- [ ] **准备测试 Linux。** 用 `uname -m` 确认目标架构，用 `java -version` 和 `bash --version` 确认现有运行环境。准备一组两三个可安全重启的测试 JAR。记录每项的目录、JAR 名、脚本路径、日志路径、运行用户、启动顺序和已有健康检查。
- [x] **写脚本回归测试。** 已用临时目录、假进程和假 `/proc` 覆盖停止失败、启动超时重试、PID 丢失、同名 JAR、相对脚本路径及进程身份不明；`bash -n` 和 `bash tests/app-smoke.sh` 在 Mac 上通过。真实 Linux 仍待测试。
- [x] **修正生命周期。** 停止失败就返回失败。用项目目录内的锁串行化启停，锁覆盖整个重启且避免被后台 Java 继承。兼容现有数字 PID 文件，发信号前按进程参数核对实际 JAR 路径，相对路径以 Linux `/proc/<pid>/cwd` 为基准。进程身份无法确认时报告状态未知。缺失有效 PID 但发现目标进程时提示人工处理，避免重复启动。启动检查超时但进程仍存活时保留有效 PID 并报未就绪，重试时也检查已有进程是否就绪。配置了 HTTP 健康检查时用它判定就绪。保留原来的人工命令入口。
- [x] **增加面板可读状态。** 保留 `status` 的人工输出，新增只读 `status --json`，返回 `running`、`stopped` 或 `unknown` 以及可确认的 PID。脚本回归测试通过。

## 第 2 天 · 后端与分组操作

- [x] **建立 SQLite 清单。** YAML 只配置监听地址、管理员密码哈希和数据库路径。SQLite 使用版本化 schema 存储组与服务；首次启动为空清单。页面创建组和服务，启动时校验 ID、组成员、绝对路径和 `app.sh` 文件。

  ```json
  {"id":"orders-api","name":"订单 API","groupId":"orders","script":"/srv/orders/api/app.sh","log":"/srv/orders/api/logs/orders-api.log"}
  ```

- [x] **实现脚本调用和操作互斥。** API 的操作值只接受 `start`、`stop`、`restart`。用参数数组调用 `/bin/bash <脚本路径> <操作>`，捕获退出码和错误输出。为整组操作预占所有成员，同一时间拒绝针对这些成员的单项操作和其他组操作。
- [x] **实现组内顺序与失败反馈。** 启动按清单顺序，停止按反序，整组重启先完整停止再启动。每一步失败时结束当前任务，页面可显示成功、失败和未执行项。Go 测试覆盖顺序、失败后的行为和并发请求。
- [x] **定义接口。** `GET /api/groups` 返回 SQLite 清单与状态；`POST/DELETE /api/groups` 和 `POST/DELETE /api/services` 管理清单。服务必须停止且没有活动任务才能删除；只移除面板登记，不动服务器文件。操作接口 `POST /api/services/{id}/actions` 和 `POST /api/groups/{id}/actions` 返回任务 ID，`GET /api/jobs/{id}` 返回各步骤结果。后台任务独立于网页请求执行。Go 测试通过。
- [x] **加单管理员登录。** 配置密码哈希和服务端会话，所有运维接口与日志流均需登录。测试覆盖未登录请求、失效会话和跨站操作请求。

## 第 3 天 · 页面与日志

- [x] **做一张服务列表。** 简体中文页面按组显示服务状态、单项和整组操作，支持新增组/应用和受限删除。停止、重启、删除前有确认；进行中的任务显示步骤和错误。
- [x] **接入日志窗口。** `GET /api/services/{id}/logs` 先返回文件尾部最多 200 行，再用 SSE 推送新内容。归档标记变化时从头续读。测试覆盖快照期间追加、空文件和客户端断开。
- [x] **增加按日期查看。** `GET /api/services/{id}/log-archives` 列出已有归档日期，`GET /api/services/{id}/log-archives/{date}` 预览指定日期。服务路径推导归档名，校验日期和授权，支持读取 gzip，并限制解压和返回的数据量。
- [x] **构建嵌入页面。** Vite 将页面构建到 `internal/web/dist` 并嵌入 Go 程序；`go test ./...`、`npm test` 通过，Linux amd64/arm64 无 CGO 构建通过。

## 第 4～5 天 · 日志归档与测试机验收

- [ ] **接每日归档。** 以 Linux 的 `logrotate` 处理 `app.sh` 的固定输出文件，示例使用 `daily`、`dateext`、`dateformat -%Y-%m-%d`、`dateyesterday`、`compress` 和 `copytruncate`。在 `postrotate` 更新面板可读的归档完成标记。归档示例 `orders-api.log-2026-11-08.gz`。确认服务器时区和实际执行时间，由唯一一个定时任务在零点附近执行。对已交给外部归档的项目，显式关闭 `app.sh` 启动时自带的轮转。部署者确认归档保留上限后再启用删除。
- [ ] **验证归档和实时衔接。** 在隔离测试目录运行 `logrotate -f -s ./test-logrotate.state ./test-logrotate.conf`，其中配置仅指向测试日志。验证写入进程的 PID 未变、轮转前后样例行各自可查、历史页可以按日期打开压缩归档。加一个快速写入用例，文件在两次轮询之间被截断并重新增长到先前读取的位置，实时页仍能识别归档并显示新日志。定时任务延误或漏跑时，单个归档可能包含多天日志。复制和截断之间的短窗口可能丢少量日志。

- [ ] **部署一组。** 上传二进制和服务器配置，用与测试 JAR 相同的非 root 账号运行面板。面板默认监听回环地址。已有 SSH 时，可用端口转发从 Mac 浏览器访问测试面板。若需要向团队开放访问，接入现有内网 HTTPS 入口。
- [ ] **验收正常流程。** 登录后能看到这组 JAR，单项启停、整组启停和重启按预定顺序工作，日志窗口跟随新增内容，页面能显示每项结果。
- [ ] **验收失败流程和重启。** 模拟成员启动失败和停不下来，确认页面能区分已经完成、失败和未执行的步骤。用实际选定的方式重启面板，验证经面板启动的 JAR 保持原 PID，且状态和日志恢复可见。测试时先单独启停面板进程，使用服务管理器部署时核对它是否会随面板结束同一控制组里的 Java。
- [ ] **交付试用。** 记录启动面板、登记服务、查看日志的操作。试用通过后，再逐组接入实际项目。
