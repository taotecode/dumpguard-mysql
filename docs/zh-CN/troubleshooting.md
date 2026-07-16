# 故障排查

首先查看命令退出码和标准错误记录。使用 `--json` 重新运行以获取稳定字段；只有在确认日志会被安全存储后才添加 `--verbose`。

## 无法加载配置

常见消息包括 `read config file`、`decode config file`、`unknown field` 和类似 `backup.root must be an absolute path` 的验证错误。

1. 运行 `dumpguard --config /absolute/path/dumpguard.yaml backup --dry-run`。
2. 检查文件只包含一个 YAML document，且只使用已记录的键。
3. 在要求绝对路径的位置将 `backup.root` 和 `pitr.binlog_dir` 设为绝对路径。
4. 确认 `database.port` 介于 `1` 和 `65535` 之间，retention 不为负数，且 `logging.level` 为 `debug`、`info`、`warn` 或 `error`。

配置和凭证错误使用退出码 `2`。

## 私有路径、权限和所有权

DumpGuard 会有意拒绝不安全或已被替换的路径。

- `config init` 创建的配置和 MySQL option file 必须使用精确的 `0600` 模式。
- 报错要求时，备份根目录、锁目录、保留 SQL 目录和私有临时目录必须使用 `0700` 模式。
- 运行用户必须拥有受保护的备份目录和产物。不要交替使用 `root` 和非特权服务账号运行。
- `credentials.file` 必须是普通文件，最终路径不得是 symlink，且打开过程中必须保持为同一文件。

在不扩大访问权限的情况下修复模式：

```console
chmod 0600 /etc/dumpguard/dumpguard.yaml /etc/dumpguard/mysql.cnf
chmod 0700 /srv/dumpguard
chown -R dumpguard:dumpguard /srv/dumpguard
```

只有在核实目标服务账号和路径后才运行 `chown`。

## 缺少必需的 MySQL 工具

`backup` 需要 `mysql` 和 `mysqldump`；`restore` 需要 `mysql` 且可能需要 `mysqldump`；`pitr preview` 需要 `mysqlbinlog`；`pitr apply` 需要 `mysql`。

安装官方 MySQL 客户端工具，并确认它们在服务的 `PATH` 中可执行：

```console
command -v mysql
command -v mysqldump
command -v mysqlbinlog
```

也可以在 `commands.mysql`、`commands.mysqldump` 和 `commands.mysqlbinlog` 中设置绝对可执行文件路径。请使用与定时进程相同的用户和环境测试。

## 非交互模式下凭证失败

精确错误 `MySQL credentials are required in non-interactive mode` 表示未找到可用来源，且 stdin 不是 TTY。DumpGuard 绝不从管道 stdin 读取密码。

凭证优先级为：

1. `--defaults-extra-file`
2. `credentials.file`
3. `DUMPGUARD_DB_PASSWORD`
4. 无回显 TTY 提示

服务建议使用 `0600` MySQL option file：

```ini
[client]
password=replace-me
```

不要把密码放入 argv、日志、YAML、shell tracing 或 issue 报告。DumpGuard 会从子进程环境中移除 `MYSQL_PWD` 和 `DUMPGUARD_DB_PASSWORD`，并且只删除它自行创建的临时 option file。

## 归档或校验和验证失败

已提交备份是不可分割的 `.sql.gz`、`.sha256` 和 `.manifest.json` 三件套。`archive checksum mismatch`、校验数据格式错误、gzip 失败或 manifest 不一致等错误表示复制不完整、损坏或替换。

```console
dumpguard verify --backup /srv/dumpguard/app/2026/07/16/20260716T010203Z-app.sql.gz --json
```

始终将三个文件保存在一起并保留它们的 basename。不要编辑校验和或 manifest 来强行通过验证。从另一份已验证备份恢复，然后调查存储、同步和所有权变化。没有已提交 manifest 的文件不会被列为有效归档。

## 恢复要求确认或安全失败

精确错误 `destructive operation requires --yes` 使用退出码 `2`。先验证和 dry-run，再显式确认：

```console
dumpguard verify --backup /srv/dumpguard/app/2026/07/16/20260716T010203Z-app.sql.gz
dumpguard restore --dry-run --backup /srv/dumpguard/app/2026/07/16/20260716T010203Z-app.sql.gz
dumpguard restore --yes --backup /srv/dumpguard/app/2026/07/16/20260716T010203Z-app.sql.gz
```

如果启用 `restore.create_pre_backup`，请确保有足够可用空间且 `mysqldump` 可用。apply 之前的失败不会改变目标；更后期的失败可能返回 `stage` 和 `sql_file`。在了解事故前保留该 SQL。

## PITR 无法选择基础备份

`pitr preview` 需要一份经验证的全量备份，其 manifest 包含可用 binlog 坐标，并与请求的数据库和时间窗口兼容。确认：

- 在请求的 `--from` 时间或之前存在已提交备份（`created_at <= --from`）。
- 其归档、校验和与 manifest 通过 `dumpguard verify`。
- manifest 记录非空 binlog 文件名和有效 position。
- `database.name`、`backup.root` 和预期恢复时间线正确。

如果旧 manifest 没有可用坐标，请创建新的全量备份。不要在 manifest 中伪造坐标。

## PITR 报告 binlog 断档或不安全文件

DumpGuard 从 `pitr.binlog_dir` 读取本地文件，要求从所选基础坐标开始的连续数字序列。起始序列缺失、数字序列断档，或匹配序列中存在 symlink、FIFO 或非普通文件时会被拒绝。前缀或数字宽度与所选序列不匹配的文件会被忽略。

对比基础 manifest 坐标和本地目录，从可信存储恢复所有必需 binlog，并保留原始文件名。不要绕过断档：无法重建丢失文件中的事务。确保 `--from` 和 `--to` 是 RFC3339 时间戳，且 `--from` 早于 `--to`。

## PITR SQL hash 不匹配

`pitr apply` 要求 preview 返回的精确 `sql_sha256`。错误 `--sql-file must be absolute and --sha256 must contain 64 hexadecimal characters` 表示 CLI 输入无效；后续 mismatch 表示 SQL 内容已改变。

```console
dumpguard pitr apply --dry-run \
  --sql-file /private/dumpguard-pitr/replay.sql \
  --sha256 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
```

使用原始绝对 `sql_file` 及其配对 digest。不要仅为批准无法解释的变更而重新计算 digest。如果来源不确定，请从可信备份和 binlog 生成新 preview。

## 超时与取消

`--timeout` 独立应用于每个外部 `mysql`、`mysqldump` 或 `mysqlbinlog` 进程。退出码 `124` 表示一条命令达到 deadline；退出码 `130` 表示取消，包括 `SIGINT` 或 `SIGTERM`。

只有在检查服务器负载、存储吞吐、锁和网络健康后才增加时长：

```console
dumpguard backup --timeout 30m
```

DumpGuard 会取消子进程树。重试之前使用 `dumpguard list` 和 `dumpguard verify` 验证归档；未提交的部分文件不是有效备份。

## 失败后保留的 SQL

恢复和 PITR 失败可以有意保留私有 SQL，以便诊断或受控恢复。JSON 错误使用 `stage` 和 `sql_file` 标识它，消息中可能出现 `SQL retained at`。

- 保持父目录为 `0700`，SQL 为 `0600`。
- 将文件视为生产数据：它可能包含 schema、数据行和数据库中存储的敏感数据。
- 移动前记录其 SHA-256，并在调查期间保留原件。
- 在了解失败 stage、目标数据库和事务影响前，绝不手动应用。
- 解决后按保留策略安全删除。

如果未报告 `sql_file`，不要假设某个部分文件安全或完整。

## 收集脱敏诊断信息

收集足以复现失败但不会公开秘密的上下文：

```console
dumpguard version --json
dumpguard backup --dry-run --json --config /etc/dumpguard/dumpguard.yaml
dumpguard list --json --config /etc/dumpguard/dumpguard.yaml
```

包含命令名、退出码、JSON `code`、`message` 和任何 `stage`；操作系统和架构；MySQL 服务器和客户端工具版本；以及路径是本地、挂载还是容器支持。按需替换主机、用户名、数据库名、绝对私有路径、归档内容和保留 SQL。

绝不附加 option file、密码、环境转储、完整配置文件、SQL、binlog 或未脱敏 manifest。即使 DumpGuard 会脱敏已知凭证值，也要手动检查每个附件。根据 [SECURITY.md](../../SECURITY.md) 私下报告疑似漏洞，不要创建公开 issue。
