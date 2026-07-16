# Point-in-Time Recovery

PITR replays local binary logs after a verified full backup. Generate and inspect retained SQL with `pitr preview`, then apply that exact file and digest with `pitr apply`.

## Prerequisites

- Keep local MySQL binary logging enabled and retain every file required by the recovery window.
- Set `pitr.binlog_dir` and `backup.root` to absolute, locally readable paths.
- Install a compatible `mysqlbinlog` and configure a `0600` credential option file.
- Maintain verified full backups whose manifests contain `binlog_file` and `binlog_position` coordinates.
- Use timezone-qualified RFC3339 values at whole-second precision; `--from` must precede `--to`.

Remote binlog fetching is unsupported. DumpGuard enumerates every later matching binlog with the selected file's prefix and numeric width, from the starting file through the directory's highest matching sequence, and requires that entire sequence to be continuous. Therefore, a missing, renamed, or unreadable matching file can block preview even when its sequence is after `--to`.

## Establish the recovery window

Choose the last known-good and first known-bad instants from application and database evidence. DumpGuard selects the latest verified base backup created no later than `--from`, then starts at its manifest's `binlog_file` and `binlog_position`. Confirm that all consecutive files through `--to` exist locally.

```text
--from 2026-07-16T09:00:00+08:00
--to   2026-07-16T09:15:00+08:00
```

## Generate a preview

Preview does not apply SQL to MySQL:

```bash
dumpguard --config /etc/dumpguard/config.yaml --json pitr preview \
  --from 2026-07-16T09:00:00+08:00 \
  --to 2026-07-16T09:15:00+08:00
```

Successful JSON includes `schema_version`, `command`, `sql_file`, `sql_sha256`, `lines`, and `transactions`. Record `sql_file` and `sql_sha256` together. Review transaction boundaries and exclude an unsafe window by generating a new preview, never by editing retained SQL.

## Protect retained SQL

Preview creates a private temporary directory and file mode `0600`. SQL can contain business data and destructive operations. Do not move it to shared storage, attach it to an issue, weaken permissions, or pass it through a shell pipeline.

Before apply, independently verify ownership, mode, free space, and SHA-256. DumpGuard copies SQL to a private execution snapshot and verifies identity and digest before and after use; replacement or in-place mutation causes failure.

## Apply the preview

Apply requires the exact absolute `sql_file`, its 64-character `sql_sha256`, and global `--yes`:

```bash
dumpguard --config /etc/dumpguard/config.yaml --json --yes pitr apply \
  --sql-file /private/tmp/dumpguard-pitr-123/replay.sql \
  --sha256 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
```

`--dry-run` validates arguments, configuration, identifier, and tool availability without applying SQL. It does not replace an isolated rehearsal. After changing the target database, base backup, window, or SQL, generate a fresh preview.

## Respond to failure

Errors identify a `stage` and may retain a safe path as `sql_file`. Preserve output, stop application traffic, and determine whether any transaction committed. A checksum, identity, permission, ownership, continuity, or snapshot error is a hard stop. Never bypass it by editing manifest, checksum, binlog, or SQL files.

Keep retained SQL only as long as analysis requires and under `0600` access. Then securely remove preview and snapshot remnants and rotate any exposed credential.

## Rehearse recovery

1. Restore the selected full backup into an isolated MySQL instance.
2. Copy a protected, continuous binlog set and reproduce production paths.
3. Run `pitr preview`, record `sql_file` and `sql_sha256`, and inspect the SQL and transaction count.
4. Run `pitr apply` with `--yes` against the isolated instance.
5. Validate schema, row counts, application invariants, and the intended stop point.
6. Repeat periodically and after MySQL, retention, credential, or storage changes.

See [Backup and restore](backup-and-restore.md) and [Troubleshooting](troubleshooting.md).
