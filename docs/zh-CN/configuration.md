# 配置参考

DumpGuard 读取一个 YAML 文档，在其上应用内置默认值，并拒绝未知字段。通过 `--config` 传入文件路径；生成的配置文件保持私有，`config init` 绝不会覆盖已有文件。

## 完整示例

以下示例包含全部受支持字段，并与 [`configs/example.yaml`](../../configs/example.yaml) 一致：

```yaml
database:
  host: localhost
  port: 3306
  user: dumpguard
  name: application

credentials:
  file: /etc/dumpguard/mysql.cnf

backup:
  root: /var/lib/dumpguard/backups
  retention_days: 365

restore:
  create_pre_backup: true

pitr:
  binlog_dir: /var/lib/mysql

commands:
  mysql: mysql
  mysqldump: mysqldump
  mysqlbinlog: mysqlbinlog

logging:
  level: info
```

## `database`

| 字段 | 必填或默认值 | 含义 |
| --- | --- | --- |
| `database.host` | 必填 | MySQL 主机名或地址；不能为空。 |
| `database.port` | `3306` | TCP 端口，取值范围为 `1` 至 `65535`（含边界）。 |
| `database.user` | 必填 | MySQL 账号名；不能为空。 |
| `database.name` | 取决于操作 | 备份、列举、恢复和 PITR 操作使用的默认数据库。 |

使用专用最小权限账号。进行隔离恢复演练时，这些字段只能指向演练实例。

## `credentials`

| 字段 | 必填或默认值 | 含义 |
| --- | --- | --- |
| `credentials.file` | 可选 | 没有 CLI 覆盖值时使用的受保护 MySQL option file。 |

Option file 通常包含 `[client]` 组。不要在 YAML 中保存密钥：

```ini
[client]
password=replace-me
```

## `backup`

| 字段 | 必填或默认值 | 含义 |
| --- | --- | --- |
| `backup.root` | 必填 | 用于归档、临时工作文件、保留的 PITR SQL 和保护性备份的绝对目录。 |
| `backup.retention_days` | `365` | 已提交备份的保留天数；必须为零或正数。 |

以 `0700` 权限创建根目录。值为 `0` 时禁用自动保留清理。

## `restore`

| 字段 | 必填或默认值 | 含义 |
| --- | --- | --- |
| `restore.create_pre_backup` | `true` | 执行完整恢复前，为目标创建保护性备份。 |

禁用该保护措施可以减少存储和运行时间，但会失去一层恢复保障。除 `--dry-run` 外，完整恢复仍必须显式提供 `--yes`。

## `pitr`

| 字段 | 必填或默认值 | 含义 |
| --- | --- | --- |
| `pitr.binlog_dir` | 取决于操作 | `pitr preview` 读取的 binary log 所在绝对本地目录。 |

DumpGuard 进程必须能够读取所选日志。Preview 会在受保护的备份根目录下写入可重放 SQL；`pitr apply` 要求提供保留的 SQL 路径及其预期 SHA-256 摘要。

## `commands`

| 字段 | 必填或默认值 | 含义 |
| --- | --- | --- |
| `commands.mysql` | `mysql` | 官方 MySQL 客户端的路径或可执行文件名。 |
| `commands.mysqldump` | `mysqldump` | 官方逻辑转储客户端的路径或可执行文件名。 |
| `commands.mysqlbinlog` | `mysqlbinlog` | 官方 binary log 客户端的路径或可执行文件名。 |

每个值都不能为空。绝对路径能减少无人值守部署对 `PATH` 的依赖。DumpGuard 直接启动这些程序，不调用 Shell。

## `logging`

| 字段 | 必填或默认值 | 含义 |
| --- | --- | --- |
| `logging.level` | `info` | `debug`、`info`、`warn` 或 `error` 之一。 |

不要把凭证或原始 SQL 写入日志。详细诊断输出应视为可能包含敏感信息。

## 凭证优先级

DumpGuard 按以下顺序选择且只选择一个凭证来源：

1. `--defaults-extra-file`
2. `credentials.file`
3. `DUMPGUARD_DB_PASSWORD`
4. 交互式 TTY 中的无回显提示

```bash
dumpguard --config ./dumpguard.yaml --defaults-extra-file /etc/dumpguard/client.cnf backup
DUMPGUARD_DB_PASSWORD='replace-me' dumpguard --config ./dumpguard.yaml backup
```

非交互执行不会从标准输入读取密码。环境变量和交互输入的密码会写入短期存在的 `0600` option file，并在使用后清理。定时任务应优先使用受保护 option file，因为环境变量可能被进程检查或诊断信息暴露。

## 权限和路径规则

- 选中的 option file 必须存在、可读、是普通文件，并且权限精确为 `0600`。
- Option file 的最终路径不能是符号链接，并且打开期间文件身份必须保持稳定。
- 即使配置文件不应包含密码，也应将其权限设为 `0600`。
- 以 `0700` 权限创建 `backup.root`，并将所有权限制为 DumpGuard 服务账号。
- `backup.root` 必须是绝对路径。传给 `--backup` 的归档路径和传给 `--sql-file` 的 SQL 路径也必须是绝对路径。
- 绝不能把密码放入命令参数、仓库文件、manifest、日志或备份名称。

```bash
chmod 0600 /etc/dumpguard/client.cnf ./dumpguard.yaml
chmod 0700 /var/lib/dumpguard/backups
```

## 验证检查清单

- [ ] YAML 只包含一个文档，并且只使用已记录字段。
- [ ] `database.host` 和 `database.user` 非空；`database.port` 位于 `1` 至 `65535` 之间。
- [ ] `database.name` 标识预期的来源或隔离恢复目标。
- [ ] 选中的凭证来源符合预期优先级，且 YAML 和参数中均无密码。
- [ ] Option file 是非符号链接的普通文件，权限精确为 `0600`。
- [ ] `backup.root` 是绝对、私有、可写路径，并具有足够容量。
- [ ] `backup.retention_days` 为零或正数，且符合保留策略。
- [ ] `restore.create_pre_backup` 符合恢复策略。
- [ ] 使用 `pitr preview` 前，确认 `pitr.binlog_dir` 是绝对路径且可读。
- [ ] 三个命令程序均解析为兼容的官方 MySQL 客户端工具。
- [ ] `logging.level` 是 `debug`、`info`、`warn` 或 `error`。
- [ ] 首次真实备份前，`dumpguard --config ./dumpguard.yaml backup --dry-run` 执行成功。

继续阅读[快速开始](getting-started.md)、[命令参考](commands.md)和[备份与恢复运行手册](backup-and-restore.md)。
