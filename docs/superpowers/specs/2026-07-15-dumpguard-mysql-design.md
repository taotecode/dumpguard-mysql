# DumpGuard for MySQL 开源重构设计规格

## 1. 项目定位

项目名称为 `DumpGuard for MySQL`，仓库标识为 `dumpguard-mysql`，CLI 命令为
`dumpguard`。

英文仓库描述：

> A secure, cross-platform Go CLI for MySQL logical backups, retention, verification,
> restores, and binlog-based point-in-time recovery.

中文定位：安全、可验证、跨平台的 MySQL 备份与时间点恢复命令行工具。

首个公开版本为 `v0.1.0`，正式支持 MySQL 5.7、8.0、8.4，运行平台为 Linux 和
macOS，构建架构覆盖 amd64 与 arm64。项目与 Oracle 无隶属关系，不使用 MySQL
或 Oracle 的官方 Logo。

首版只支持本地文件系统，不加入 S3、OSS 或其他远端存储后端，以控制发布范围。

## 2. 目标与非目标

### 2.1 目标

- 用一个统一、可脚本化的 CLI 替代现有多个 Bash 入口。
- 提供 MySQL 逻辑备份、保留策略、完整性校验、全量恢复和 binlog 时间点恢复。
- 确保密码不进入进程参数、日志和 Git 跟踪文件。
- 为自动化场景提供非交互模式、明确退出码、幂等的临时文件清理和并发锁。
- 用单元测试、命令级测试和真实 MySQL 集成测试证明关键行为。
- 提供可复现的跨平台构建、版本发布、校验和和社区治理文件。

### 2.2 非目标

- 不保持旧 Bash 参数、旧配置文件或旧目录布局的运行时兼容性。
- 不自行实现 MySQL 逻辑备份格式或 binlog 解析器。
- 不在首版加入远端对象存储、Web UI、守护进程、Kubernetes Operator 或多租户功能。
- 不把表级 grep 过滤当作可靠的 PITR 能力；PITR 首版按数据库和时间范围执行。

## 3. CLI 契约

```text
dumpguard config init      创建示例配置
dumpguard backup           执行逻辑备份、校验和保留清理
dumpguard list             列出备份及校验状态
dumpguard verify           验证指定备份
dumpguard restore          恢复全量备份
dumpguard pitr preview     预览时间范围内的 binlog SQL
dumpguard pitr apply       确认后执行时间点恢复
dumpguard version           显示版本、构建信息和依赖状态
```

全局参数包括：

- `--config PATH`：指定 YAML 配置文件。
- `--json`：输出机器可读的 JSON 结果。
- `--dry-run`：只验证参数、依赖和执行计划，不修改数据库或归档。
- `--yes`：确认具有破坏性的恢复操作，非交互环境必须显式提供。
- `--timeout DURATION`：限制单次外部命令执行时间。
- `--verbose`：输出诊断信息，但仍然自动脱敏凭证。

`restore` 与 `pitr apply` 默认拒绝无终端确认的执行；在 CI、cron 或其他非交互环境
中必须同时使用 `--yes`。所有命令使用非零退出码表示失败，并在错误输出中提供命令
阶段、可保留的中间文件路径和恢复建议。

## 4. 配置与凭证

配置格式统一为 YAML。配置只保存连接地址、端口、默认数据库、归档根目录、保留
天数、外部命令路径和日志级别，不保存明文密码。

凭证按以下优先级获取：

1. 显式 `--defaults-extra-file PATH`，要求文件权限为 `0600`。
2. 配置中的 `credentials.file`，同样要求权限为 `0600`。
3. `DUMPGUARD_DB_PASSWORD` 环境变量，适合短生命周期自动化任务。
4. 交互式终端输入密码；非交互环境不主动读取标准输入。

Go 程序将安全凭证文件传给 `mysql`、`mysqldump` 和 `mysqlbinlog`，不使用
`--password=...`，不执行用户配置文件的 Shell `source`。所有临时凭证和临时 SQL
文件通过 `os.CreateTemp` 创建，设置严格权限并注册 `defer`/`signal` 清理逻辑。

数据库名和表名必须通过 MySQL 标识符校验，只允许字母、数字、下划线和合法的
非 ASCII 字符序列；禁止将未经校验的用户输入直接拼接到 SQL 或正则表达式中。

## 5. 备份数据流与产物

一次备份按以下顺序执行：

1. 加载并校验配置，检查 `mysqldump`、`mysql`、`tar` 和 `gzip`。
2. 获取文件锁，建立带随机后缀的临时工作目录。
3. 为每个目标数据库调用 `mysqldump`，使用适用于 MySQL 5.7、8.0、8.4 的公共参数。
4. 写入压缩 SQL，计算 SHA-256，收集服务器版本、备份时间、数据库名和 binlog/GTID 元数据。
5. 写入 manifest，重新读取归档并执行结构完整性检查。
6. 将完整产物原子移动到最终目录，最后按保留天数清理旧归档。

最终目录结构：

```text
<backup-root>/<database>/<YYYY>/<MM>/<DD>/<timestamp>-<database>.sql.gz
<backup-root>/<database>/<YYYY>/<MM>/<DD>/<timestamp>-<database>.sql.gz.sha256
<backup-root>/<database>/<YYYY>/<MM>/<DD>/<timestamp>-<database>.manifest.json
```

任何阶段失败都不会覆盖已有归档；临时目录和临时凭证会清理，压缩包、校验文件和
manifest 必须整体存在才会被 `list` 视为有效备份。

## 6. 恢复与 PITR

全量恢复流程先验证归档、校验 SHA-256、解压到隔离临时目录，再执行一次恢复前保护性
备份。保护性备份失败时立即终止，不允许继续覆盖目标数据库。恢复完成后执行数据库、
表和记录级验证；验证失败时返回非零退出码并保留日志和临时 SQL。

PITR 流程由 `preview` 和 `apply` 共享同一个可重放 SQL 文件：

1. 验证起止时间、数据库名和 binlog 目录。
2. 读取不晚于起始时间的最近一次校验通过的全量备份 manifest；`v0.1.0` 使用其
   binlog file/position 起点，坐标缺失时拒绝 PITR 且不回退旧备份，不宣称 GTID
   过滤支持。
3. 从挂载到本机的 binlog 目录安全枚举起点及后续连续文件，调用 `mysqlbinlog`
   的 `--base64-output=AUTO --verbose` 生成可直接重放的 SQL 临时文件。
4. `preview` 输出摘要、SQL 行数、提交事务数量、SHA-256 和临时文件路径；成功或失败
   都保留 SQL 文件供人工审查。
5. `apply` 必须同时接收同一 SQL 文件和 `preview` 返回的 SHA-256；原文件通过
   `Lstat/Open/Fstat` 校验后复制到 `0700` 目录中的 `0600` 私有快照，复制过程计算
   SHA-256。摘要一致后删除快照路径，并在 `--yes` 确认下把同一快照文件描述符交给
   `mysql` 执行，避免原文件被同 inode 原地改写后改变实际执行字节。

首版不提供不可靠的表名文本过滤，不在远程服务器上假设本地存在 binlog 文件；远程
binlog 必须由用户先挂载或复制到本机指定目录。PITR 失败时保留 SQL 文件，便于人工
审查和重试。

## 7. Go 模块边界

```text
cmd/dumpguard/        CLI 入口、版本注入和命令注册
internal/config/      YAML 解析、默认值和配置校验
internal/runner/      外部命令执行、超时、退出码和日志脱敏
internal/mysql/       MySQL 客户端参数、版本探测和验证查询
internal/archive/     归档路径、压缩、manifest、SHA-256 和保留清理
internal/pitr/        binlog 时间范围提取、预览和应用
internal/lock/        跨平台文件锁
internal/logging/     结构化日志与 JSON 输出
tests/integration/    Docker MySQL 集成测试和测试夹具
```

各模块通过小接口协作，核心业务函数接收 `context.Context` 并返回错误，不在库代码
中直接 `os.Exit`，便于单元测试和命令级测试替换外部工具。

## 8. 测试与 CI

### 8.1 单元测试

覆盖配置校验、路径布局、标识符校验、参数构造、敏感字段脱敏、manifest、校验和、
保留策略、锁竞争、时间范围和错误码。

### 8.2 命令级测试

用假的 `mysql`、`mysqldump` 和 `mysqlbinlog` 可执行文件覆盖成功、失败、超时、中断、
非零退出码和凭证不泄漏场景，不依赖本机 MySQL 服务。

### 8.3 集成测试

GitHub Actions 使用 Docker 矩阵运行 MySQL 5.7、8.0、8.4，覆盖全量备份、校验、重复
备份、并发锁、恢复前备份、全量恢复、binlog preview、binlog apply 和失败重试。

每次提交至少运行 `gofmt`、`go vet ./...`、`go test ./...`、静态检查和跨平台构建；
打版本标签后由 GoReleaser 构建 Linux/macOS 的 amd64/arm64 二进制、源码包和 SHA-256
校验文件。

## 9. 开源治理与迁移

项目采用 Apache-2.0，附带 `NOTICE` 和 MySQL 商标独立声明。仓库包含贡献指南、
行为准则、安全漏洞私下报告政策、支持说明、变更日志、Issue 模板、PR 模板、CI 和
Release 工作流。

新版本根目录只保留 Go CLI。旧 Bash 脚本从运行路径移除，`MIGRATION.md` 提供旧
命令到新命令的迁移映射；旧实现保留在 Git 历史中，不作为受支持的兼容层继续发布。

README 同时提供英文主文档和简体中文文档，明确真实验证过的兼容性，不再声明未提供
证据的 Docker、macOS 或其他环境支持。

## 10. 验收标准

- `go test ./...`、`go vet ./...` 和静态检查全部通过。
- MySQL 5.7、8.0、8.4 集成测试全部通过。
- 备份归档、manifest、SHA-256 和保留清理可重复验证。
- 恢复前保护性备份失败时不会执行正式恢复。
- PITR preview 与 apply 使用同一份可重放 SQL 及可信 SHA-256，失败时保留可审查文件。
- `ps`、日志、Git diff 和测试输出中不出现明文数据库密码。
- `dumpguard --help`、`config init`、`version` 和 `--json` 输出稳定且可脚本化。
- GitHub 仓库具备许可证、治理、CI、Release、迁移和贡献所需文件。
