# Getting started

This guide takes you from a clean machine to a verified backup and an isolated restore drill. Run destructive commands only after reviewing their inputs.

## Prerequisites

- Linux or macOS on amd64 or arm64.
- A reachable MySQL 5.7, 8.0, or 8.4 server.
- Official `mysql`, `mysqldump`, and `mysqlbinlog` client programs compatible with the server.
- A MySQL account with the privileges needed to read the selected databases and, for restore drills, write to the isolated target.
- Go 1.22 or later only when installing from source.

Confirm the client programs are available:

```bash
mysql --version
mysqldump --version
mysqlbinlog --version
```

## Install from a release

Download the archive matching your operating system and architecture from [GitHub Releases](https://github.com/taotecode/dumpguard-mysql/releases). Verify the archive against the published `checksums.txt`, extract it, and install the binary on your `PATH`.

```bash
sha256sum -c checksums.txt --ignore-missing
tar -xzf dumpguard-mysql_0.1.0_linux_amd64.tar.gz
install -m 0755 dumpguard /usr/local/bin/dumpguard
dumpguard version
```

On macOS, use `shasum -a 256` to compare the archive digest when `sha256sum` is unavailable.

## Install from source

Build an immutable binary from a reviewed checkout:

```bash
git clone https://github.com/taotecode/dumpguard-mysql.git
cd dumpguard-mysql
git checkout v0.1.0
go build -trimpath -o ./bin/dumpguard ./cmd/dumpguard
./bin/dumpguard version
```

## Create the protected paths

Store MySQL credentials in an option file rather than a command argument. The file must be a regular, non-symlink file with exact mode `0600`.

```bash
sudo install -d -m 0700 /etc/dumpguard
sudo install -m 0600 /dev/null /etc/dumpguard/client.cnf
sudo sh -c 'printf "%s\n" "[client]" "password=replace-me" > /etc/dumpguard/client.cnf'
sudo chmod 0600 /etc/dumpguard/client.cnf
```

The backup root contains SQL and metadata and must remain private. Create it with mode `0700` and grant access only to the account that runs DumpGuard.

```bash
sudo install -d -m 0700 /var/lib/dumpguard/backups
```

## Initialize configuration

`config init` creates a private configuration file without overwriting an existing file. Run it from the directory where you want relative setup defaults to be based, then edit all environment-specific values.

```bash
dumpguard --config ./dumpguard.yaml config init
chmod 0600 ./dumpguard.yaml
```

At minimum, review `database.host`, `database.port`, `database.user`, `database.name`, `credentials.file`, `backup.root`, and `pitr.binlog_dir`. See the [configuration reference](configuration.md) for every field.

## Validate with dry-run

Backup dry-run validates the configuration structure, required MySQL tool availability, and an explicitly configured option file when present. It does not connect to MySQL or validate database identifiers, server access, privileges, target availability, or whether the backup root is writable. It creates no archive and does not prove that a real backup will succeed.

```bash
dumpguard --config ./dumpguard.yaml backup --dry-run
dumpguard --config ./dumpguard.yaml --json backup --dry-run
```

Resolve every validation error before proceeding. Do not put a password in shell history or a process argument.

## Create the first backup

Create a backup for `database.name`, or repeat `--database` to select explicit databases. A successful backup commits compressed SQL, a SHA-256 checksum, and a JSON manifest as one archive set.

```bash
dumpguard --config ./dumpguard.yaml backup
dumpguard --config ./dumpguard.yaml backup --database application
```

Keep the command output: it contains the absolute archive path needed by verification and restore commands.

## List and verify archives

List committed archives, then verify a selected archive before relying on it. `--backup` must be an absolute path to the compressed SQL archive.

```bash
dumpguard --config ./dumpguard.yaml list
dumpguard --config ./dumpguard.yaml list --database application
dumpguard verify --backup /var/lib/dumpguard/backups/application/2026/07/16/20260716T010203Z-application.sql.gz
```

Verification checks the archive triplet, checksum, gzip stream, and manifest consistency. Copy all files in the archive set together when moving backups.

## Run an isolated restore drill

Never use the production target for a first restore test. Start a separate MySQL instance with no production network access, create a dedicated configuration whose `database.host` and `database.name` point only to that instance, and use separate credentials.

First verify the archive triplet without changing or connecting to the target. Restore dry-run does not validate the isolated server or its credentials:

```bash
dumpguard --config ./drill.yaml restore --dry-run --backup /var/lib/dumpguard/backups/application/2026/07/16/20260716T010203Z-application.sql.gz
```

Inspect the isolated target, the selected archive, and `restore.create_pre_backup`. Then explicitly authorize the restore:

```bash
dumpguard --config ./drill.yaml restore --yes --backup /var/lib/dumpguard/backups/application/2026/07/16/20260716T010203Z-application.sql.gz
```

Afterward, verify schema objects, representative rows, application-level invariants, and the protective pre-backup when enabled. Record the recovery time and repeat the drill on a schedule.

## Next steps

- Read the [configuration reference](configuration.md) before deploying automation.
- Follow the [backup and restore runbook](backup-and-restore.md) for retention, archive movement, and recovery operations.
- Prepare point-in-time recovery with the [PITR runbook](pitr.md).
- Use the [command reference](commands.md) when scripting stable CLI and JSON output.
- Review the [troubleshooting guide](troubleshooting.md) and [security policy](../SECURITY.md) before production use.
