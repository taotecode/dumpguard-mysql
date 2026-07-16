# Troubleshooting

Start with the command's exit code and standard-error record. Re-run with `--json` for stable fields and add `--verbose` only after confirming that logs will be stored securely.

## Configuration cannot be loaded

Typical messages include `read config file`, `decode config file`, `unknown field`, and validation errors such as `backup.root must be an absolute path`.

1. Run `dumpguard --config /absolute/path/dumpguard.yaml backup --dry-run`.
2. Check that the file contains one YAML document and only documented keys.
3. Make `backup.root` and `pitr.binlog_dir` absolute where required.
4. Confirm `database.port` is between `1` and `65535`, retention is not negative, and `logging.level` is `debug`, `info`, `warn`, or `error`.

Configuration and credential errors exit with code `2`.

## Private paths, permissions, and ownership

DumpGuard deliberately rejects insecure or replaced paths.

- Configuration created by `config init` and MySQL option files must have exact mode `0600`.
- Backup roots, lock directories, retained-SQL directories, and private temporary directories must use mode `0700` where reported.
- The running user must own protected backup directories and artifacts. Do not run alternating invocations as `root` and an unprivileged service account.
- `credentials.file` must be a regular file, must not be a final-path symlink, and must remain the same file while opened.

Repair modes without broadening access:

```console
chmod 0600 /etc/dumpguard/dumpguard.yaml /etc/dumpguard/mysql.cnf
chmod 0700 /srv/dumpguard
chown -R dumpguard:dumpguard /srv/dumpguard
```

Run `chown` only after verifying the intended service account and path.

## Required MySQL tools are missing

`backup` needs `mysql` and `mysqldump`; `restore` needs `mysql` and may need `mysqldump`; `pitr preview` needs `mysqlbinlog`; `pitr apply` needs `mysql`.

Install the official MySQL client tools and confirm they are executable on the service's `PATH`:

```console
command -v mysql
command -v mysqldump
command -v mysqlbinlog
```

Alternatively, set absolute executable paths under `commands.mysql`, `commands.mysqldump`, and `commands.mysqlbinlog`. Test using the same user and environment as the scheduled process.

## Credentials fail in non-interactive mode

The exact error `MySQL credentials are required in non-interactive mode` means no usable source was found and stdin is not a TTY. DumpGuard never reads a password from piped stdin.

Credential priority is:

1. `--defaults-extra-file`
2. `credentials.file`
3. `DUMPGUARD_DB_PASSWORD`
4. A no-echo TTY prompt

For services, prefer a `0600` MySQL option file:

```ini
[client]
password=replace-me
```

Do not put passwords in argv, logs, YAML, shell tracing, or issue reports. DumpGuard removes `MYSQL_PWD` and `DUMPGUARD_DB_PASSWORD` from child-process environments and deletes only option files it creates temporarily.

## Archive or checksum verification fails

A committed backup is an indivisible `.sql.gz`, `.sha256`, and `.manifest.json` triplet. Errors such as `archive checksum mismatch`, malformed checksum data, gzip failures, or manifest disagreement indicate incomplete copying, corruption, or replacement.

```console
dumpguard verify --backup /srv/dumpguard/app/2026/07/16/20260716T010203Z-app.sql.gz --json
```

Keep all three files together and preserve their basenames. Do not edit a checksum or manifest to make verification pass. Restore from another verified backup, then investigate storage, synchronization, and ownership changes. Files without the committed manifest are not listed as valid archives.

## Restore asks for confirmation or fails safely

The exact error `destructive operation requires --yes` exits with code `2`. First verify and dry-run, then provide explicit confirmation:

```console
dumpguard verify --backup /srv/dumpguard/app/2026/07/16/20260716T010203Z-app.sql.gz
dumpguard restore --dry-run --backup /srv/dumpguard/app/2026/07/16/20260716T010203Z-app.sql.gz
dumpguard restore --yes --backup /srv/dumpguard/app/2026/07/16/20260716T010203Z-app.sql.gz
```

If `restore.create_pre_backup` is enabled, ensure enough free space and that `mysqldump` is available. A failure before apply leaves the target unchanged; a later failure may return `stage` and `sql_file`. Preserve retained SQL until the incident is understood.

## PITR cannot select a base backup

`pitr preview` needs a verified full backup whose manifest contains usable binlog coordinates and is compatible with the requested database and window. Confirm that:

- A committed backup exists at or before the requested `--from` time (`created_at <= --from`).
- Its archive, checksum, and manifest pass `dumpguard verify`.
- The manifest records a non-empty binlog filename and valid position.
- `database.name`, `backup.root`, and the intended recovery timeline are correct.

Create a fresh full backup if older manifests have no usable coordinates. Do not invent coordinates in a manifest.

## PITR reports binlog gaps or unsafe files

DumpGuard reads local files from `pitr.binlog_dir` and requires a continuous numeric sequence beginning at the selected base coordinate. A missing starting sequence, a gap in the numeric sequence, or a symlink, FIFO, or non-regular file within the matching sequence is rejected. Files whose prefix or numeric width does not match the selected sequence are ignored.

Compare the base manifest coordinate with the local directory, restore every required binlog from trusted storage, and preserve original filenames. Do not bypass a gap: transactions in the missing file cannot be reconstructed. Ensure `--from` and `--to` are RFC3339 timestamps and that `--from` precedes `--to`.

## PITR SQL hash does not match

`pitr apply` requires the exact `sql_sha256` returned by preview. The error `--sql-file must be absolute and --sha256 must contain 64 hexadecimal characters` indicates invalid CLI input; a later mismatch means the SQL contents changed.

```console
dumpguard pitr apply --dry-run \
  --sql-file /private/dumpguard-pitr/replay.sql \
  --sha256 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
```

Use the original absolute `sql_file` and its paired digest. Do not recompute a digest merely to approve an unexplained change. Generate a new preview from trusted backups and binlogs if provenance is uncertain.

## Timeouts and cancellation

`--timeout` applies independently to each external `mysql`, `mysqldump`, or `mysqlbinlog` process. Exit code `124` means one command reached its deadline; exit code `130` means cancellation, including `SIGINT` or `SIGTERM`.

Increase the duration only after checking server load, storage throughput, locks, and network health:

```console
dumpguard backup --timeout 30m
```

DumpGuard cancels the child process tree. Verify the archive with `dumpguard list` and `dumpguard verify` before retrying; uncommitted partial files are not valid backups.

## Retained SQL after a failure

Restore and PITR failures can intentionally retain private SQL for diagnosis or controlled recovery. JSON errors identify it using `stage` and `sql_file`, and the message may say `SQL retained at`.

- Keep the parent directory at `0700` and SQL at `0600`.
- Treat the file as production data: it may contain schema, rows, and secrets stored in the database.
- Record its SHA-256 before moving it and preserve the original while investigating.
- Never apply it manually until the failed stage, target database, and transaction implications are understood.
- Securely remove it after resolution according to your retention policy.

If no `sql_file` is reported, do not assume a partial file is safe or complete.

## Collect redacted diagnostics

Collect enough context to reproduce the failure without publishing secrets:

```console
dumpguard version --json
dumpguard backup --dry-run --json --config /etc/dumpguard/dumpguard.yaml
dumpguard list --json --config /etc/dumpguard/dumpguard.yaml
```

Include the command name, exit code, JSON `code`, `message`, and any `stage`; operating system and architecture; MySQL server and client-tool versions; and whether the path is local, mounted, or container-backed. Replace hosts, usernames, database names, absolute private paths, archive contents, and retained SQL as needed.

Never attach option files, passwords, environment dumps, full configuration files, SQL, binlogs, or unredacted manifests. Check every attachment manually even though DumpGuard redacts known credential values. Report suspected vulnerabilities through [SECURITY.md](../SECURITY.md), not a public issue.
