# Changelog

This project follows [Semantic Versioning](https://semver.org/). Notable changes are documented here.

## [Unreleased]

## [0.1.0] - 2026-07-16

### 中文

DumpGuard for MySQL `v0.1.0` 是首个公开版本，提供可校验的逻辑备份、受保护的全量恢复和基于本地 binlog 的时间点恢复。

#### 新增

- 提供统一的 `dumpguard` CLI，支持配置初始化、备份、列表、校验、全量恢复、PITR preview/apply 和版本查询。
- 每份正式备份包含 gzip SQL、SHA-256 校验文件和带版本的 JSON manifest，并使用原子发布流程。
- 提供稳定的文本与 JSON 输出、明确的退出码，以及针对每个外部进程的超时控制。
- 提供完整的英文与简体中文用户指南、运维手册、故障排查和开发文档。
- 支持 Linux 与 macOS 的 amd64、arm64 发布产物。

#### 安全

- 密码不会进入命令参数；支持私有 MySQL option file、环境变量回退和终端无回显输入。
- 校验 option file 的 `0600` 权限并拒绝最终路径符号链接，临时凭证使用后自动清理。
- Restore 和 PITR 在修改数据库前验证输入，并要求显式提供 `--yes`。
- PITR apply 使用 SHA-256 绑定 preview 生成的私有 SQL，降低文件替换和误操作风险。

#### 兼容性

- 集成测试覆盖 MySQL 5.7、8.0 和 8.4 的真实备份、恢复与 PITR 流程。
- 运行时需要安装与目标服务端兼容的官方 `mysql`、`mysqldump` 和 `mysqlbinlog` 工具。

#### 升级说明

- 本版本使用 Go 1.22 CLI 和严格 YAML 配置，替代旧 Shell 入口与 INI 配置。
- 旧归档不会被自动识别为 DumpGuard 正式备份。迁移前请阅读 [迁移指南](https://github.com/taotecode/dumpguard-mysql/blob/v0.1.0/MIGRATION.md)，并在隔离环境完成恢复演练。

### English

DumpGuard for MySQL `v0.1.0` is the first public release, providing verifiable logical backups, guarded full restores, and point-in-time recovery from local binary logs.

#### Added

- Unified `dumpguard` CLI for configuration, backup, listing, verification, guarded restore, PITR preview/apply, and version output.
- Atomic gzip archive publication with SHA-256 checksum and versioned JSON manifest sidecars.
- Stable text and JSON output with explicit exit codes and per-process timeouts.
- English and Simplified Chinese user, operations, troubleshooting, and development documentation.
- Release archives for Linux and macOS on amd64 and arm64.

#### Security

- Password-free argv, credential-source precedence, exact `0600` option-file checks, final-path symlink rejection, and temporary credential cleanup.
- Private `0700` archive subdirectories, no-replace archive publication, file-identity checks, and protected recovery snapshots.
- Explicit confirmation for destructive operations and SHA-256 binding for retained PITR SQL.
- Credential, environment, command, and error redaction across external process boundaries.

#### Compatibility

- End-to-end backup, restore, and PITR integration coverage for MySQL 5.7, 8.0, and 8.4.
- Compatible official `mysql`, `mysqldump`, and `mysqlbinlog` tools are required at runtime.

#### Migration

- Replaced the legacy shell entrypoints and INI configuration with a Go 1.22 CLI and strict YAML configuration.
- Legacy archives are not automatically recognized as committed DumpGuard backups. Read the [migration guide](https://github.com/taotecode/dumpguard-mysql/blob/v0.1.0/MIGRATION.md) and complete an isolated restore drill before cutover.

[Unreleased]: https://github.com/taotecode/dumpguard-mysql/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/taotecode/dumpguard-mysql/releases/tag/v0.1.0
