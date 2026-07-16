# 快速开始

本指南将带你从干净环境开始，完成一次已验证备份和隔离恢复演练。执行破坏性命令前必须检查其全部输入。

## 前置条件

- amd64 或 arm64 架构的 Linux 或 macOS。
- 可连接的 MySQL 5.7、8.0 或 8.4 服务。
- 与服务端兼容的官方 `mysql`、`mysqldump` 和 `mysqlbinlog` 客户端程序。
- MySQL 账号具备读取所选数据库所需的权限；恢复演练账号还需具备隔离目标的写入权限。
- 仅从源码安装时需要 Go 1.22 或更高版本。

确认客户端程序可用：

```bash
mysql --version
mysqldump --version
mysqlbinlog --version
```

## 从 Release 安装

从 [GitHub Releases](https://github.com/taotecode/dumpguard-mysql/releases) 下载与操作系统和架构匹配的压缩包。使用发布的 `checksums.txt` 验证压缩包，然后解压并将二进制文件安装到 `PATH`。

```bash
sha256sum -c checksums.txt --ignore-missing
tar -xzf dumpguard-mysql_0.1.0_linux_amd64.tar.gz
install -m 0755 dumpguard /usr/local/bin/dumpguard
dumpguard version
```

在 macOS 上，如果没有 `sha256sum`，请使用 `shasum -a 256` 比对压缩包摘要。

## 从源码安装

从已审查的代码检出版本构建固定二进制文件：

```bash
git clone https://github.com/taotecode/dumpguard-mysql.git
cd dumpguard-mysql
git checkout v0.1.0
go build -trimpath -o ./bin/dumpguard ./cmd/dumpguard
./bin/dumpguard version
```

## 创建受保护路径

MySQL 凭证应存入 option file，不要放在命令参数中。该文件必须是普通文件、不能是符号链接，并且权限必须精确为 `0600`。

```bash
sudo install -d -m 0700 /etc/dumpguard
sudo install -m 0600 /dev/null /etc/dumpguard/client.cnf
sudo sh -c 'printf "%s\n" "[client]" "password=replace-me" > /etc/dumpguard/client.cnf'
sudo chmod 0600 /etc/dumpguard/client.cnf
```

备份根目录包含 SQL 和元数据，必须保持私有。以 `0700` 权限创建目录，并且只允许运行 DumpGuard 的账号访问。

```bash
sudo install -d -m 0700 /var/lib/dumpguard/backups
```

## 初始化配置

`config init` 会创建私有配置文件，并且不会覆盖已有文件。请在希望作为相对初始化默认值基础的目录中运行，然后编辑所有与环境相关的值。

```bash
dumpguard --config ./dumpguard.yaml config init
chmod 0600 ./dumpguard.yaml
```

至少检查 `database.host`、`database.port`、`database.user`、`database.name`、`credentials.file`、`backup.root` 和 `pitr.binlog_dir`。全部字段参见[配置参考](configuration.md)。

## 使用 dry-run 验证

Backup dry-run 会验证配置结构、必需 MySQL 工具是否可用，以及显式配置的 option file（如果存在）。它不会连接 MySQL，也不会验证数据库标识符、服务端访问、权限、目标可用性或备份根目录是否可写。该操作不会创建归档，也不能证明真实备份一定成功。

```bash
dumpguard --config ./dumpguard.yaml backup --dry-run
dumpguard --config ./dumpguard.yaml --json backup --dry-run
```

继续操作前应解决所有验证错误。不要让密码出现在 Shell 历史或进程参数中。

## 创建首次备份

为 `database.name` 创建备份，或重复使用 `--database` 显式选择数据库。备份成功后，压缩 SQL、SHA-256 校验和与 JSON manifest 会作为一个归档集合提交。

```bash
dumpguard --config ./dumpguard.yaml backup
dumpguard --config ./dumpguard.yaml backup --database application
```

保留命令输出，其中包含验证和恢复命令所需的绝对归档路径。

## 列举和验证归档

先列举已提交归档，再验证选中的归档后才可依赖它。`--backup` 必须是压缩 SQL 归档的绝对路径。

```bash
dumpguard --config ./dumpguard.yaml list
dumpguard --config ./dumpguard.yaml list --database application
dumpguard verify --backup /var/lib/dumpguard/backups/application/2026/07/16/20260716T010203Z-application.sql.gz
```

验证过程会检查归档三件套、校验和、gzip 数据流和 manifest 一致性。移动备份时必须一起复制归档集合中的全部文件。

## 执行隔离恢复演练

首次恢复测试绝不能使用生产目标。启动一个不能访问生产网络的独立 MySQL 实例，创建专用配置，将 `database.host` 和 `database.name` 仅指向该实例，并使用独立凭证。

先验证归档三件套，不修改也不连接目标。Restore dry-run 不会验证隔离服务端或其凭证：

```bash
dumpguard --config ./drill.yaml restore --dry-run --backup /var/lib/dumpguard/backups/application/2026/07/16/20260716T010203Z-application.sql.gz
```

检查隔离目标、所选归档和 `restore.create_pre_backup`，然后显式授权恢复：

```bash
dumpguard --config ./drill.yaml restore --yes --backup /var/lib/dumpguard/backups/application/2026/07/16/20260716T010203Z-application.sql.gz
```

完成后验证 Schema 对象、代表性数据行、应用层不变量，以及启用时创建的保护性预备份。记录恢复耗时，并按计划定期重复演练。

## 后续步骤

- 部署自动化前阅读[配置参考](configuration.md)。
- 按照[备份与恢复运行手册](backup-and-restore.md)管理保留策略、归档移动和恢复操作。
- 使用 [PITR 运行手册](pitr.md)准备时间点恢复。
- 编写稳定 CLI 和 JSON 输出脚本时查阅[命令参考](commands.md)。
- 投入生产前阅读[故障排查指南](troubleshooting.md)和[安全策略](../../SECURITY.md)。
