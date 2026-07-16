# DumpGuard for MySQL

Secure, verifiable MySQL logical backups, restores, and point-in-time recovery.

[简体中文](README.zh-CN.md) | [Security](SECURITY.md) | [Contributing](CONTRIBUTING.md) | [Apache-2.0](LICENSE)

DumpGuard is a single Go CLI that coordinates the official `mysql`, `mysqldump`, and `mysqlbinlog` tools. It writes gzip archives with SHA-256 and JSON manifests, verifies artifacts before restore, and keeps PITR SQL private and replayable.

## Compatibility

| Server | Linux | macOS | amd64 | arm64 |
| --- | --- | --- | --- | --- |
| MySQL 5.7 | Yes | Yes | Yes | Yes |
| MySQL 8.0 | Yes | Yes | Yes | Yes |
| MySQL 8.4 | Yes | Yes | Yes | Yes |

The Docker integration matrix validates MySQL 5.7, 8.0, and 8.4 on Linux. The release build targets Linux and macOS on amd64 and arm64. Install matching official MySQL client tools separately.

## Install

Download a release archive, or build with Go 1.22 or newer:

```sh
go install github.com/taotecode/dumpguard-mysql/cmd/dumpguard@latest
dumpguard version
```

## Quick start

```sh
dumpguard --config ./dumpguard.yaml config init
chmod 0600 ./dumpguard.yaml
dumpguard --config ./dumpguard.yaml backup --dry-run
dumpguard --config ./dumpguard.yaml backup
```

Edit the generated YAML before use. `backup.root` and `pitr.binlog_dir` must be absolute paths. The backup root must be private (`0700`).

Credentials are selected in this order: `--defaults-extra-file`, `credentials.file`, `DUMPGUARD_DB_PASSWORD`, then a no-echo TTY prompt. Option files must be regular, non-symlink files with exact mode `0600`. Environment and prompted passwords are written to a temporary `0600` option file and removed after the operation. Do not pass passwords on the command line.

## Commands

```sh
dumpguard --config ./dumpguard.yaml backup --database app
dumpguard --config ./dumpguard.yaml list --database app
dumpguard verify --backup /var/lib/dumpguard/backups/app/2026/07/16/example.sql.gz
dumpguard --config ./dumpguard.yaml restore --dry-run --backup /absolute/backup.sql.gz
dumpguard --config ./dumpguard.yaml restore --yes --backup /absolute/backup.sql.gz
dumpguard --config ./dumpguard.yaml pitr preview --from 2026-07-16T01:00:00Z --to 2026-07-16T02:00:00Z --json
dumpguard --config ./dumpguard.yaml pitr apply --yes --sql-file /private/replay.sql --sha256 <digest>
```

`restore` and `pitr apply` modify databases and require `--yes`. Always test restores in an isolated server first. PITR requires local, continuous binlog files and a checksum-valid base backup at or before `--from`. Failed restore/PITR operations may retain a private SQL file; the error output reports its path for diagnosis.

Global options include `--json`, `--dry-run`, `--timeout`, `--verbose`, and `--config`. Each external process receives its own timeout. JSON output has a stable `schema_version` field.

## Development

```sh
make test
make integration
make check-docs
```

See [MIGRATION.md](MIGRATION.md) for migration from the former shell scripts, [SUPPORT.md](SUPPORT.md) for help, and [CHANGELOG.md](CHANGELOG.md) for releases.

MySQL is a trademark of Oracle Corporation and/or its affiliates. DumpGuard is an independent project and is not affiliated with Oracle.
