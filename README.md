<div align="center">

# DumpGuard for MySQL

**Secure, verifiable logical backups, guarded restores, and point-in-time recovery.**

[![CI](https://github.com/taotecode/dumpguard-mysql/actions/workflows/ci.yml/badge.svg)](https://github.com/taotecode/dumpguard-mysql/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/taotecode/dumpguard-mysql?display_name=tag&sort=semver)](https://github.com/taotecode/dumpguard-mysql/releases)
[![Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License](https://img.shields.io/github/license/taotecode/dumpguard-mysql)](LICENSE)

[简体中文](README.zh-CN.md) · [Quick start](docs/getting-started.md) · [Command reference](docs/commands.md) · [Troubleshooting](docs/troubleshooting.md) · [Contributing](CONTRIBUTING.md)

</div>

## Overview

DumpGuard is a single Go CLI that coordinates the official `mysql`, `mysqldump`, and `mysqlbinlog` tools without invoking a shell. Every committed backup is a three-file archive set: compressed SQL, SHA-256 checksum, and JSON manifest. Restore and PITR paths verify their inputs before changing a database.

It is designed for operators who want auditable MySQL backup automation without placing passwords in command arguments, logs, or YAML.

## Why DumpGuard

| Capability | Operational guarantee |
| --- | --- |
| Verifiable archives | Atomic publication, gzip validation, SHA-256, and versioned manifest metadata |
| Guarded restore | Checksum verification, optional protective backup, private SQL extraction, and explicit `--yes` |
| Replayable PITR | Selects a valid base backup, reads continuous local binlogs, retains private SQL, and requires its SHA-256 before apply |
| Credential safety | Private option files, exact `0600` checks, no final-path symlinks, no password in argv, and cleanup of temporary credentials |
| Predictable automation | Stable JSON records, per-process timeouts, cancellation, process-tree cleanup, and deterministic exit codes |
| Tested compatibility | Real backup, restore, and PITR workflows against MySQL 5.7, 8.0, and 8.4 |

## How It Works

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

DumpGuard orchestrates official MySQL tools; it does not implement a proprietary dump format or database protocol.

## Compatibility

| MySQL server | Integration tested | Linux amd64/arm64 | macOS amd64/arm64 |
| --- | --- | --- | --- |
| 5.7 | Backup + restore + PITR | Supported | Supported |
| 8.0 | Backup + restore + PITR | Supported | Supported |
| 8.4 | Backup + restore + PITR | Supported | Supported |

Release archives target Linux and macOS on amd64 and arm64. The installed official MySQL client tools must be compatible with the target server.

## Requirements

- Go 1.22 or newer when building from source.
- Official `mysql`, `mysqldump`, and `mysqlbinlog` executables on `PATH`, or absolute paths in YAML.
- An absolute backup root owned by the DumpGuard process and secured with mode `0700`.
- A MySQL option file secured with exact mode `0600`, or another supported credential source.
- Local, continuous MySQL binlog files for PITR.

See the [configuration reference](docs/configuration.md) before using DumpGuard in production.

## Install

### Release archive

Download the archive for your operating system and architecture from [GitHub Releases](https://github.com/taotecode/dumpguard-mysql/releases), verify it with `checksums.txt`, then place `dumpguard` on your `PATH`.

```sh
dumpguard version
```

### Build from source

```sh
go install github.com/taotecode/dumpguard-mysql/cmd/dumpguard@latest
dumpguard version
```

## Quick Start

```sh
# Create a private configuration without embedding a password.
dumpguard --config ./dumpguard.yaml config init
chmod 0600 ./dumpguard.yaml

# Edit database, backup, PITR, and command paths, then validate the workflow.
dumpguard --config ./dumpguard.yaml backup --dry-run

# Create and list a verified backup.
dumpguard --config ./dumpguard.yaml backup --database app
dumpguard --config ./dumpguard.yaml list --database app
```

Credentials are selected in this order: `--defaults-extra-file`, `credentials.file`, `DUMPGUARD_DB_PASSWORD`, then a no-echo TTY prompt. Never place a password in a command argument.

## Common Workflows

### Backup and verify

```sh
dumpguard --config ./dumpguard.yaml --json backup --database app
dumpguard verify --backup /var/lib/dumpguard/backups/app/2026/07/16/20260716T010203Z-app.sql.gz
```

### Restore

```sh
dumpguard --config ./dumpguard.yaml restore --dry-run --backup /absolute/backup.sql.gz
dumpguard --config ./dumpguard.yaml restore --yes --backup /absolute/backup.sql.gz
```

### Point-in-time recovery

```sh
dumpguard --config ./dumpguard.yaml --json pitr preview \
  --from 2026-07-16T01:00:00Z \
  --to 2026-07-16T02:00:00Z

dumpguard --config ./dumpguard.yaml pitr apply --yes \
  --sql-file /private/replay.sql \
  --sha256 <digest-from-preview>
```

Read the [backup and restore runbook](docs/backup-and-restore.md) and [PITR runbook](docs/pitr.md) before operating on production data.

## Documentation

| Guide | Description |
| --- | --- |
| [Getting started](docs/getting-started.md) | Prerequisites, first backup, verification, and restore drill |
| [Configuration](docs/configuration.md) | Complete YAML and credential reference |
| [Commands](docs/commands.md) | Commands, flags, JSON output, and exit codes |
| [Backup and restore](docs/backup-and-restore.md) | Archive lifecycle and guarded recovery runbook |
| [Point-in-time recovery](docs/pitr.md) | Binlog prerequisites, preview, apply, and retained SQL |
| [Troubleshooting](docs/troubleshooting.md) | Diagnosis based on stable errors and exit codes |
| [Development](docs/development.md) | Build, test, integration matrix, and release workflow |
| [Migration](MIGRATION.md) | Migration from the removed shell entrypoints |

## Security

`restore` and `pitr apply` modify databases and require explicit `--yes`. Always test recovery in an isolated MySQL instance first. Treat backup archives, manifests, credentials, and retained PITR SQL as sensitive data. Report vulnerabilities privately according to [SECURITY.md](SECURITY.md).

## Community and License

Contributions are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md), and [SUPPORT.md](SUPPORT.md). DumpGuard is available under the [Apache License 2.0](LICENSE).

MySQL is a trademark of Oracle Corporation and/or its affiliates. DumpGuard is an independent project and is not affiliated with or endorsed by Oracle.
