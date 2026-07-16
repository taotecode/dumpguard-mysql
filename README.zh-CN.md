# DumpGuard for MySQL

面向 MySQL 的安全、可校验逻辑备份、全量恢复与时间点恢复工具。

[English](README.md) | [安全策略](SECURITY.md) | [贡献指南](CONTRIBUTING.md) | [Apache-2.0](LICENSE)

DumpGuard 通过单一 Go CLI 编排官方 `mysql`、`mysqldump` 和 `mysqlbinlog`。每份备份都包含 gzip 归档、SHA-256 校验文件和 JSON manifest；恢复前强制校验，PITR SQL 使用私有文件保存。

## 兼容性

支持 MySQL 5.7、8.0、8.4；发布目标为 Linux/macOS 的 amd64/arm64。Docker 集成矩阵会真实验证三个 MySQL 版本。运行前需另行安装匹配版本的官方 MySQL 客户端工具。

## 安装与初始化

```sh
go install github.com/taotecode/dumpguard-mysql/cmd/dumpguard@latest
dumpguard --config ./dumpguard.yaml config init
chmod 0600 ./dumpguard.yaml
```

编辑生成的 YAML。`backup.root` 与 `pitr.binlog_dir` 必须为绝对路径，备份根目录权限必须是 `0700`。

凭证优先级为：`--defaults-extra-file`、`credentials.file`、`DUMPGUARD_DB_PASSWORD`、终端无回显输入。option file 必须是非符号链接的普通文件且权限严格为 `0600`。不要把密码放入命令行参数。

## 常用命令

```sh
dumpguard --config ./dumpguard.yaml backup --dry-run
dumpguard --config ./dumpguard.yaml backup --database app
dumpguard --config ./dumpguard.yaml list --database app
dumpguard verify --backup /absolute/backup.sql.gz
dumpguard --config ./dumpguard.yaml restore --dry-run --backup /absolute/backup.sql.gz
dumpguard --config ./dumpguard.yaml restore --yes --backup /absolute/backup.sql.gz
dumpguard --config ./dumpguard.yaml pitr preview --from 2026-07-16T01:00:00Z --to 2026-07-16T02:00:00Z --json
dumpguard --config ./dumpguard.yaml pitr apply --yes --sql-file /private/replay.sql --sha256 <digest>
```

`restore` 和 `pitr apply` 会修改数据库，必须显式提供 `--yes`。生产恢复前务必在隔离实例演练。PITR 依赖连续的本地 binlog，以及不晚于 `--from` 的有效全量备份。失败时可能保留私有 SQL 文件，错误输出会给出路径。

开发命令：`make test`、`make integration`、`make check-docs`。旧 Shell 用户请阅读 [MIGRATION.md](MIGRATION.md)。

MySQL 是 Oracle Corporation 及/或其关联公司的商标。本项目独立开发，与 Oracle 无关联或背书关系。
