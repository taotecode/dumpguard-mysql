# 备份与恢复

本运行手册覆盖全量备份生命周期。在生产环境使用前，请先在隔离的 MySQL 实例上完成演练。

## 归档格式与布局

每个正式备份都是 `<backup.root>/<database>/<YYYY>/<MM>/<DD>/` 下不可变的三文件集合：

```text
/var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.sql.gz
/var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.sql.gz.sha256
/var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.manifest.json
```

gzip 文件包含逻辑转储；`.sha256` sidecar 将摘要与归档文件名绑定；带版本的 manifest 记录 `database`、`created_at`、服务端与转储工具版本、`binlog_file`、`binlog_position` 和 `gtid_executed`。DumpGuard 原子发布临时文件，并最后链接 manifest，因此 manifest 是提交标记。不要重命名、编辑或拆散三文件集合。

## 选择数据库与保留策略

未提供 `--database` 时，DumpGuard 备份配置中的数据库。重复 `--database` 可选择多个数据库，重复 `--exclude-database` 可从自动发现结果中排除数据库：

```bash
dumpguard --config /etc/dumpguard/config.yaml backup \
  --database app --database audit --exclude-database scratch
```

`backup.retention_days` 控制成功发布后的清理。`0` 禁用按时间清理；否则删除早于截止时间的正式三文件集合。不完整文件永远不是有效备份。设置定时任务前，应根据恢复策略确认存储容量、排除项和保留周期。

## 检查并校验备份

列出正式归档，并在复制或恢复前校验绝对归档路径：

```bash
dumpguard --config /etc/dumpguard/config.yaml list --database app
dumpguard verify --backup /var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.sql.gz
```

校验要求三文件集合完整，会验证 checksum 语法和文件名、重新计算 SHA-256、完整读取 gzip 流，并检查 manifest 身份和时间戳。任何失败都应视为损坏或传输不完整；请从可信副本替换整个三文件集合。

## 安全使用 dry-run

在不写入归档的情况下预检备份要求。恢复 `--dry-run` 只执行只读归档校验，不修改 MySQL：

```bash
dumpguard --config /etc/dumpguard/config.yaml --dry-run backup --database app
dumpguard --config /etc/dumpguard/config.yaml --dry-run restore \
  --backup /var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.sql.gz
```

Dry-run 只是预检，不代表凭证、服务端权限、可用空间或之后的生产操作一定成功。

## 执行受保护的恢复

恢复会修改配置中的数据库，并要求全局 `--yes` 标志。保持 `restore.create_pre_backup: true`，使 DumpGuard 在应用所选归档前创建并校验一份新的全量备份：

```bash
dumpguard --config /etc/dumpguard/config.yaml --timeout 2h --yes restore \
  --backup /var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.sql.gz
```

DumpGuard 会在预备份之前校验源归档，在启用时创建预备份，然后再次校验源归档。接着，它会复制并校验私有归档快照，将该快照解压到模式为 `0600` 的临时 SQL 文件，再不经过 Shell 将 SQL 传给 `mysql`。禁用预备份会减少恢复选择，因此必须准备等效且独立校验过的回滚点。

## 处理失败与保留 SQL

恢复失败会报告阶段。解压或 MySQL 应用开始后，DumpGuard 可能保留私有 SQL，并在错误中以 `sql_file` 暴露其绝对路径。不要将该文件粘贴到 issue 或日志中：它可能包含 schema 和数据。应限制访问，仅为诊断保留，校验相关归档三文件集合，并在事件解决后安全删除。

发生部分应用后，切勿盲目重试。应确定是否已有事务提交，为受影响服务端创建新快照，并选择已知良好的恢复点。

## 生产运行手册

1. 确认目标 host、port、database、维护窗口、可用空间，以及凭证文件模式 `0600`。
2. 运行 `list`，选择归档，并对其绝对 `.sql.gz` 路径运行 `verify`。
3. 将完整三文件集合复制到受保护的恢复存储，并记录其 SHA-256。
4. 使用 `--dry-run` 运行恢复，然后在隔离 MySQL 实例上用同一归档演练。
5. 停止应用写入，或将应用切换到维护模式。
6. 使用 `--yes` 运行恢复；保留输出，并识别生成的预备份。
7. 校验 schema、行数、应用读写和复制健康状态。
8. 仅在校验完成后恢复流量；保留审计证据，并安全清理保留 SQL。

相关流程请参阅[配置](configuration.md)、[命令参考](commands.md)、[PITR](pitr.md)和[故障排查](troubleshooting.md)。
