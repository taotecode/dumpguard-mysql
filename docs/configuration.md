# Configuration reference

DumpGuard reads one YAML document, applies built-in defaults, and rejects unknown fields. Pass its path with `--config`; generated configuration files are private and are never overwritten by `config init`.

## Complete example

This example contains every supported field and matches [`configs/example.yaml`](../configs/example.yaml):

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

| Field | Required or default | Meaning |
| --- | --- | --- |
| `database.host` | Required | MySQL host name or address; must not be empty. |
| `database.port` | `3306` | TCP port in the inclusive range `1` to `65535`. |
| `database.user` | Required | MySQL account name; must not be empty. |
| `database.name` | Operation-dependent | Default database used by backup, listing, restore, and PITR operations. |

Use a dedicated least-privilege account. For an isolated restore drill, point these fields only to the drill instance.

## `credentials`

| Field | Required or default | Meaning |
| --- | --- | --- |
| `credentials.file` | Optional | Protected MySQL option file used when no CLI override is present. |

The option file normally contains a `[client]` group. Keep secrets out of YAML:

```ini
[client]
password=replace-me
```

## `backup`

| Field | Required or default | Meaning |
| --- | --- | --- |
| `backup.root` | Required | Absolute directory used for archives, temporary work, retained PITR SQL, and protective backups. |
| `backup.retention_days` | `365` | Number of days to retain committed backups; must be zero or positive. |

Create the root with mode `0700`. A value of `0` disables automatic retention pruning.

## `restore`

| Field | Required or default | Meaning |
| --- | --- | --- |
| `restore.create_pre_backup` | `true` | Create a protective backup of the target before applying a full restore. |

Disabling this safeguard reduces storage and runtime but removes a recovery layer. Full restore still requires explicit `--yes` unless run with `--dry-run`.

## `pitr`

| Field | Required or default | Meaning |
| --- | --- | --- |
| `pitr.binlog_dir` | Operation-dependent | Absolute local directory containing the binary logs read by `pitr preview`. |

The DumpGuard process must be able to read the selected logs. A preview writes replayable SQL under the protected backup root; `pitr apply` requires the retained SQL path and its expected SHA-256 digest.

## `commands`

| Field | Required or default | Meaning |
| --- | --- | --- |
| `commands.mysql` | `mysql` | Path or executable name for the official MySQL client. |
| `commands.mysqldump` | `mysqldump` | Path or executable name for the official logical dump client. |
| `commands.mysqlbinlog` | `mysqlbinlog` | Path or executable name for the official binary-log client. |

Every value must be non-empty. Absolute paths make unattended deployments less dependent on `PATH`. DumpGuard starts these programs directly without invoking a shell.

## `logging`

| Field | Required or default | Meaning |
| --- | --- | --- |
| `logging.level` | `info` | One of `debug`, `info`, `warn`, or `error`. |

Do not send credentials or raw SQL to logs. Treat verbose diagnostic output as potentially sensitive.

## Credential precedence

DumpGuard selects exactly one credential source in this order:

1. `--defaults-extra-file`
2. `credentials.file`
3. `DUMPGUARD_DB_PASSWORD`
4. No-echo prompt on an interactive TTY

```bash
dumpguard --config ./dumpguard.yaml --defaults-extra-file /etc/dumpguard/client.cnf backup
DUMPGUARD_DB_PASSWORD='replace-me' dumpguard --config ./dumpguard.yaml backup
```

Non-interactive execution does not read a password from standard input. Environment and prompted passwords are written to a short-lived `0600` option file and cleaned up after use. Prefer a protected option file for scheduled jobs because environment variables can be exposed by process inspection or diagnostics.

## Permission and path rules

- A selected option file must exist, be readable, be a regular file, and have exact mode `0600`.
- The final option-file path must not be a symbolic link, and its identity must remain stable while opened.
- Keep the configuration file at `0600` even though it should not contain a password.
- Create `backup.root` with mode `0700` and restrict ownership to the DumpGuard service account.
- `backup.root` must be absolute. Archive paths passed to `--backup` and SQL paths passed to `--sql-file` must also be absolute.
- Never place passwords in command arguments, repository files, manifests, logs, or backup names.

```bash
chmod 0600 /etc/dumpguard/client.cnf ./dumpguard.yaml
chmod 0700 /var/lib/dumpguard/backups
```

## Validation checklist

- [ ] The YAML contains exactly one document and only documented fields.
- [ ] `database.host` and `database.user` are non-empty; `database.port` is between `1` and `65535`.
- [ ] `database.name` identifies the intended source or isolated restore target.
- [ ] The selected credential source follows the expected precedence and no password appears in YAML or arguments.
- [ ] The option file is a non-symlink regular file with exact mode `0600`.
- [ ] `backup.root` is absolute, private, writable, and has sufficient capacity.
- [ ] `backup.retention_days` is zero or positive and matches the retention policy.
- [ ] `restore.create_pre_backup` reflects the recovery policy.
- [ ] `pitr.binlog_dir` is absolute and readable before using `pitr preview`.
- [ ] All three command programs resolve to compatible official MySQL client tools.
- [ ] `logging.level` is `debug`, `info`, `warn`, or `error`.
- [ ] `dumpguard --config ./dumpguard.yaml backup --dry-run` succeeds before the first live backup.

Continue with the [getting started guide](getting-started.md), [command reference](commands.md), and [backup and restore runbook](backup-and-restore.md).
