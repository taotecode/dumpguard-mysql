# Migration from the Shell Scripts

The Go CLI is intentionally not command-line or archive-layout compatible with the removed shell entrypoints. Keep the old deployment available until a new DumpGuard backup and isolated restore have both been verified.

## Command Mapping

| Former entrypoint | Replacement |
| --- | --- |
| `run_mysql_backup.sh`, `sql_backups.sh` | `dumpguard backup` |
| `sql_list_backups.sh` | `dumpguard list` and `dumpguard verify` |
| `sql_restore.sh` | `dumpguard restore --yes --backup /absolute/file.sql.gz` |
| `sql_binlog_restore.sh` | `dumpguard pitr preview`, then `dumpguard pitr apply --yes` |

## Configuration Changes

Generate YAML with `dumpguard --config ./dumpguard.yaml config init`, then migrate values using the [configuration reference](docs/configuration.md). Passwords are no longer read from shell-sourced variables or positional arguments. Use a private MySQL option file, `DUMPGUARD_DB_PASSWORD` as a controlled fallback, or a TTY prompt.

Legacy dumps do not have DumpGuard's committed archive triplet and are not returned by `dumpguard list`. Preserve them according to the existing retention policy; do not rename them to mimic DumpGuard artifacts.

## Safe Cutover

1. Install matching official MySQL client tools and the `dumpguard` binary.
2. Create YAML and a `0600` option file; create a process-owned `0700` backup root.
3. Run `dumpguard backup --dry-run`.
4. Create a fresh DumpGuard backup and run `dumpguard verify`.
5. Restore it into an isolated MySQL instance and compare expected data.
6. If PITR is required, follow the [PITR runbook](docs/pitr.md) using copied binlogs and an isolated target.
7. Switch the scheduler only after the recovery drill succeeds.
8. Monitor the first scheduled run and preserve the old schedule in a disabled state during the rollback window.

## Rollback

If verification or recovery fails, disable the new schedule and restore the previous scheduler configuration. Do not delete DumpGuard artifacts while investigating; their checksum and manifest are diagnostic evidence. The old shell entrypoints remain available in Git history, but they are unsupported and must not be copied back into the current runtime tree.
