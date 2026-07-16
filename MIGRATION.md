# Migration from the shell scripts

The Go CLI is intentionally not command-line compatible with the removed scripts. Keep the old deployment unchanged until a new backup and isolated restore have both been verified.

| Former entrypoint | Replacement |
| --- | --- |
| `run_mysql_backup.sh`, `sql_backups.sh` | `dumpguard backup` |
| `sql_list_backups.sh` | `dumpguard list` and `dumpguard verify` |
| `sql_restore.sh` | `dumpguard restore --yes --backup /absolute/file.sql.gz` |
| `sql_binlog_restore.sh` | `dumpguard pitr preview`, then `dumpguard pitr apply --yes` |

Convert settings to YAML with `dumpguard config init`. Passwords are no longer read from shell-sourced variables or positional arguments; use a private MySQL option file, the environment fallback, or a TTY prompt. Archive layout and manifest/checksum sidecars are new, so legacy dumps are not automatically considered committed DumpGuard archives. Retain old backups according to your existing policy, create a fresh DumpGuard backup, run `dumpguard verify`, and test restore/PITR before switching scheduled jobs.
