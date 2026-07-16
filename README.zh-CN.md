<div align="center">

# DumpGuard for MySQL

**安全、可校验的 MySQL 逻辑备份、受保护恢复与时间点恢复工具。**

[![CI](https://github.com/taotecode/dumpguard-mysql/actions/workflows/ci.yml/badge.svg)](https://github.com/taotecode/dumpguard-mysql/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/taotecode/dumpguard-mysql?display_name=tag&sort=semver)](https://github.com/taotecode/dumpguard-mysql/releases)
[![Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License](https://img.shields.io/github/license/taotecode/dumpguard-mysql)](LICENSE)

[English](README.md) · [快速开始](docs/zh-CN/getting-started.md) · [命令参考](docs/zh-CN/commands.md) · [故障排查](docs/zh-CN/troubleshooting.md) · [参与贡献](CONTRIBUTING.md)

</div>

## 概览

DumpGuard 是一个 Go CLI，它不调用 Shell，而是编排官方 `mysql`、`mysqldump` 和 `mysqlbinlog` 工具。每份正式备份由三个文件组成：压缩 SQL、SHA-256 校验文件和 JSON manifest。全量恢复与 PITR 在修改数据库之前都会验证输入。

它面向需要可审计 MySQL 备份自动化的运维人员，不会把密码写入命令参数、日志或 YAML。

## 为什么选择 DumpGuard

| 能力 | 运行保障 |
| --- | --- |
| 可校验归档 | 原子发布、gzip 验证、SHA-256 和带版本的 manifest 元数据 |
| 受保护恢复 | 校验和验证、可选保护性备份、私有 SQL 解压与显式 `--yes` |
| 可重放 PITR | 选择有效基础备份、读取连续本地 binlog、保留私有 SQL，并在应用前强制校验 SHA-256 |
| 凭证安全 | 私有 option file、严格 `0600` 校验、拒绝最终路径符号链接、密码不进入 argv、临时凭证自动清理 |
| 可预测自动化 | 稳定 JSON 记录、单进程超时、取消、进程树清理和确定性退出码 |
| 经过验证的兼容性 | 对 MySQL 5.7、8.0、8.4 真实执行备份、恢复与 PITR |

## 工作原理

```mermaid
flowchart LR
    DB[(MySQL)] -->|mysqldump| B[DumpGuard backup]
    B --> A[SQL.gz + SHA-256 + manifest]
    A --> V[verify]
    V -->|verified archive| R[guarded restore]
    A -->|base coordinates| P[PITR preview]
    L[(local binlogs)] --> P
    P --> S[private replay SQL + SHA-256]
    S -->|explicit apply| DB
```

DumpGuard 编排官方 MySQL 工具，不实现私有 dump 格式或数据库协议。

## 兼容性

| MySQL 服务端 | 集成测试 | Linux amd64/arm64 | macOS amd64/arm64 |
| --- | --- | --- | --- |
| 5.7 | 备份 + 恢复 + PITR | 支持 | 支持 |
| 8.0 | 备份 + 恢复 + PITR | 支持 | 支持 |
| 8.4 | 备份 + 恢复 + PITR | 支持 | 支持 |

Release 产物覆盖 Linux 与 macOS 的 amd64、arm64。已安装的官方 MySQL 客户端工具必须与目标服务端兼容。

## 前置条件

- 从源码构建时需要 Go 1.22 或更高版本。
- `PATH` 中存在官方 `mysql`、`mysqldump`、`mysqlbinlog`，或在 YAML 中使用绝对路径。
- 备份根目录必须是绝对路径、归 DumpGuard 进程所有，并使用 `0700` 权限。
- MySQL option file 必须严格使用 `0600` 权限，或使用其他受支持的凭证来源。
- PITR 需要本地、连续的 MySQL binlog 文件。

生产使用前请阅读[配置参考](docs/zh-CN/configuration.md)。

## 安装

### Release 压缩包

从 [GitHub Releases](https://github.com/taotecode/dumpguard-mysql/releases) 下载适合操作系统和架构的压缩包，使用 `checksums.txt` 校验，然后把 `dumpguard` 放入 `PATH`。

```sh
dumpguard version
```

### 从源码构建

```sh
go install github.com/taotecode/dumpguard-mysql/cmd/dumpguard@latest
dumpguard version
```

## 快速开始

```sh
# 创建不包含密码的私有配置。
dumpguard --config ./dumpguard.yaml config init
chmod 0600 ./dumpguard.yaml

# 编辑数据库、备份、PITR 和命令路径，然后验证流程。
dumpguard --config ./dumpguard.yaml backup --dry-run

# 创建并列出可校验备份。
dumpguard --config ./dumpguard.yaml backup --database app
dumpguard --config ./dumpguard.yaml list --database app
```

凭证选择顺序为：`--defaults-extra-file`、`credentials.file`、`DUMPGUARD_DB_PASSWORD`、终端无回显输入。不要把密码放入命令参数。

## 常用工作流

### 备份与校验

```sh
dumpguard --config ./dumpguard.yaml --json backup --database app
dumpguard verify --backup /var/lib/dumpguard/backups/app/2026/07/16/20260716T010203Z-app.sql.gz
```

### 全量恢复

```sh
dumpguard --config ./dumpguard.yaml restore --dry-run --backup /absolute/backup.sql.gz
dumpguard --config ./dumpguard.yaml restore --yes --backup /absolute/backup.sql.gz
```

### 时间点恢复

```sh
dumpguard --config ./dumpguard.yaml --json pitr preview \
  --from 2026-07-16T01:00:00Z \
  --to 2026-07-16T02:00:00Z

dumpguard --config ./dumpguard.yaml pitr apply --yes \
  --sql-file /private/replay.sql \
  --sha256 <digest-from-preview>
```

操作生产数据前，请阅读[备份与恢复运行手册](docs/zh-CN/backup-and-restore.md)和 [PITR 运行手册](docs/zh-CN/pitr.md)。

## 文档

| 指南 | 内容 |
| --- | --- |
| [快速开始](docs/zh-CN/getting-started.md) | 前置条件、首次备份、校验和恢复演练 |
| [配置参考](docs/zh-CN/configuration.md) | 完整 YAML 与凭证参考 |
| [命令参考](docs/zh-CN/commands.md) | 命令、flags、JSON 输出和退出码 |
| [备份与恢复](docs/zh-CN/backup-and-restore.md) | 归档生命周期与受保护恢复手册 |
| [时间点恢复](docs/zh-CN/pitr.md) | binlog 前置条件、preview、apply 和保留 SQL |
| [故障排查](docs/zh-CN/troubleshooting.md) | 基于稳定错误和退出码进行诊断 |
| [开发指南](docs/zh-CN/development.md) | 构建、测试、集成矩阵和发布流程 |
| [迁移指南](MIGRATION.md) | 从已移除的 Shell 入口迁移 |

## 安全

`restore` 与 `pitr apply` 会修改数据库，必须显式提供 `--yes`。始终先在隔离 MySQL 实例中演练恢复。备份归档、manifest、凭证和保留的 PITR SQL 都应视为敏感数据。漏洞请按照 [SECURITY.md](SECURITY.md) 私下报告。

## 社区与许可证

欢迎参与贡献。请阅读 [CONTRIBUTING.md](CONTRIBUTING.md)、[CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) 和 [SUPPORT.md](SUPPORT.md)。DumpGuard 使用 [Apache License 2.0](LICENSE)。

MySQL 是 Oracle Corporation 及/或其关联公司的商标。DumpGuard 是独立项目，与 Oracle 无关联，也未获得其背书。
