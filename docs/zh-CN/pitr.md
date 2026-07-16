# 时间点恢复

PITR 在已校验的全量备份之后重放本地 binlog。使用 `pitr preview` 生成并检查保留 SQL，再使用 `pitr apply` 应用完全相同的文件和摘要。

## 前置条件

- 保持本地 MySQL binlog 启用，并保留恢复窗口所需的每个文件。
- 将 `pitr.binlog_dir` 和 `backup.root` 设置为本地可读的绝对路径。
- 安装兼容的 `mysqlbinlog`，并配置 `0600` 的凭证 option file。
- 保留已校验的全量备份，其 manifest 包含 `binlog_file` 和 `binlog_position` 坐标。
- 使用带时区、精确到整秒的 RFC3339 值；`--from` 必须早于 `--to`。

不支持远程拉取 binlog。DumpGuard 会枚举与所选文件 prefix 和数字 width 相同的全部后续匹配 binlog，从起始文件直到目录中最高的匹配序号，并要求整个序列连续。因此，即使缺失、改名或不可读的匹配文件序号位于 `--to` 之后，也可能阻止 preview。

## 确定恢复窗口

根据应用和数据库证据选择最后一个已知正常时刻和第一个已知异常时刻。DumpGuard 选择创建时间不晚于 `--from` 的最新已校验基础备份，然后从其 manifest 的 `binlog_file` 和 `binlog_position` 开始。确认到 `--to` 的所有连续文件都存在于本地。

```text
--from 2026-07-16T09:00:00+08:00
--to   2026-07-16T09:15:00+08:00
```

## 生成预览

Preview 不会向 MySQL 应用 SQL：

```bash
dumpguard --config /etc/dumpguard/config.yaml --json pitr preview \
  --from 2026-07-16T09:00:00+08:00 \
  --to 2026-07-16T09:15:00+08:00
```

成功 JSON 包含 `schema_version`、`command`、`sql_file`、`sql_sha256`、`lines` 和 `transactions`。将 `sql_file` 与 `sql_sha256` 一并记录。检查事务边界，并通过生成新预览来排除不安全窗口，绝不要编辑保留 SQL。

## 保护保留 SQL

Preview 会创建私有临时目录和模式为 `0600` 的文件。SQL 可能包含业务数据和破坏性操作。不要将其移动到共享存储、附加到 issue、降低权限，或通过 Shell 管道传递。

Apply 前，应独立校验所有者、模式、可用空间和 SHA-256。DumpGuard 会将 SQL 复制到私有执行快照，并在使用前后校验身份和摘要；路径替换或原地修改都会导致失败。

## 应用预览

Apply 要求准确的绝对 `sql_file`、其 64 字符 `sql_sha256`，以及全局 `--yes`：

```bash
dumpguard --config /etc/dumpguard/config.yaml --json --yes pitr apply \
  --sql-file /private/tmp/dumpguard-pitr-123/replay.sql \
  --sha256 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
```

`--dry-run` 会校验参数、配置、标识符和工具可用性，但不应用 SQL。它不能替代隔离演练。目标数据库、基础备份、窗口或 SQL 变化后，应重新生成预览。

## 响应失败

错误会标识 `stage`，并可能以 `sql_file` 保留安全路径。保留输出，停止应用流量，并确认是否已有事务提交。checksum、身份、权限、所有权、连续性或快照错误都必须立即停止。绝不要通过编辑 manifest、checksum、binlog 或 SQL 文件绕过错误。

保留 SQL 仅应在分析所需期间存在，并保持 `0600` 访问。之后安全删除预览和快照残留，并轮换任何已暴露凭证。

## 演练恢复

1. 将所选全量备份恢复到隔离 MySQL 实例。
2. 复制受保护且连续的 binlog 集合，并复现生产路径。
3. 运行 `pitr preview`，记录 `sql_file` 和 `sql_sha256`，检查 SQL 和事务数。
4. 对隔离实例使用 `--yes` 运行 `pitr apply`。
5. 校验 schema、行数、应用不变量和预期停止点。
6. 定期演练，并在 MySQL、保留策略、凭证或存储变化后重新演练。

请参阅[备份与恢复](backup-and-restore.md)和[故障排查](troubleshooting.md)。
