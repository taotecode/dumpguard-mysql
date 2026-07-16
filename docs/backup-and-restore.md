# Backup and Restore

This runbook covers the full-backup lifecycle. Practice it against an isolated MySQL instance before using it in production.

## Archive format and layout

Each committed backup is an immutable triplet under `<backup.root>/<database>/<YYYY>/<MM>/<DD>/`:

```text
/var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.sql.gz
/var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.sql.gz.sha256
/var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.manifest.json
```

The gzip file contains the logical dump. The `.sha256` sidecar binds its digest to the archive filename. The versioned manifest records `database`, `created_at`, server and dump-tool versions, `binlog_file`, `binlog_position`, and `gtid_executed`. DumpGuard publishes temporary files atomically and links the manifest last, so the manifest is the commit marker. Do not rename, edit, or separate triplet members.

## Select databases and retention

Without `--database`, DumpGuard backs up the configured database. Repeat `--database` to select databases and repeat `--exclude-database` to omit databases from discovery:

```bash
dumpguard --config /etc/dumpguard/config.yaml backup \
  --database app --database audit --exclude-database scratch
```

`backup.retention_days` controls pruning after successful publication. `0` disables time-based pruning; otherwise, committed triplets older than the cutoff are removed. Incomplete files are never valid backups. Confirm storage capacity, exclusions, and retention against your recovery policy before scheduling the command.

## Inspect and verify backups

List committed archives and verify an absolute archive path before copying or restoring it:

```bash
dumpguard --config /etc/dumpguard/config.yaml list --database app
dumpguard verify --backup /var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.sql.gz
```

Verification requires the complete triplet, validates checksum syntax and filename, recomputes SHA-256, reads the complete gzip stream, and checks manifest identity and timestamps. Treat any failure as corruption or an incomplete transfer; replace the entire triplet from a trusted copy.

## Use dry-run safely

Preview backup requirements without writing an archive. Restore `--dry-run` performs read-only archive verification and does not modify MySQL:

```bash
dumpguard --config /etc/dumpguard/config.yaml --dry-run backup --database app
dumpguard --config /etc/dumpguard/config.yaml --dry-run restore \
  --backup /var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.sql.gz
```

Dry-run is a preflight check, not proof that credentials, server privileges, free space, or a later production operation will succeed.

## Perform a guarded restore

Restore changes the configured database and requires the global `--yes` flag. Keep `restore.create_pre_backup: true` so DumpGuard creates and verifies a new full backup before applying the selected archive:

```bash
dumpguard --config /etc/dumpguard/config.yaml --timeout 2h --yes restore \
  --backup /var/lib/dumpguard/app/2026/07/16/20260716T090000Z-app.sql.gz
```

DumpGuard verifies the source before the pre-backup, creates the pre-backup when enabled, and verifies the source again. It then copies and verifies a private archive snapshot, decompresses that snapshot into a temporary SQL file with mode `0600`, and passes the SQL to `mysql` without a shell. Disabling the pre-backup reduces recovery options and requires an equivalent, independently verified rollback point.

## Handle failures and retained SQL

Restore failures report a stage. Once decompression or MySQL application starts, DumpGuard may retain private SQL and expose its absolute path as `sql_file`. Do not paste that file into issues or logs: it can contain schema and data. Restrict access, preserve it only for diagnosis, verify the surrounding archive triplet, and securely remove it after resolving the incident.

Never retry blindly after a partial apply. Determine whether transactions committed, take a fresh snapshot of the affected server, and choose a known-good recovery point.

## Production runbook

1. Confirm the target host, port, database, maintenance window, free space, and credential file mode `0600`.
2. Run `list`, select an archive, and run `verify` on its absolute `.sql.gz` path.
3. Copy the complete triplet to protected recovery storage and record its SHA-256.
4. Run restore with `--dry-run`, then rehearse the same archive on an isolated MySQL instance.
5. Stop application writes or place the application in maintenance mode.
6. Run restore with `--yes`; retain output and identify any generated pre-backup.
7. Validate schema, row counts, application reads and writes, and replication health.
8. Resume traffic only after validation; preserve audit evidence and clean retained SQL securely.

See [Configuration](configuration.md), [Command reference](commands.md), [PITR](pitr.md), and [Troubleshooting](troubleshooting.md) for related procedures.
