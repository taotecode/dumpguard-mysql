# Support

## Where to Ask

- Use a GitHub issue for reproducible defects.
- Use GitHub Discussions for usage and operational questions when enabled.
- Use private vulnerability reporting for security issues; see [SECURITY.md](SECURITY.md).

This community project does not provide a guaranteed response or recovery SLA.

## Before Opening an Issue

1. Read [Getting started](docs/getting-started.md) and [Troubleshooting](docs/troubleshooting.md).
2. Run `dumpguard version` and confirm the installed MySQL client-tool versions.
3. Run the operation with `--json` when possible.
4. Verify the archive with `dumpguard verify` before requesting restore help.
5. Reproduce destructive workflows in an isolated MySQL instance.

## Diagnostic Information

Include:

- DumpGuard version, commit, and build date.
- Operating system and architecture.
- MySQL server, `mysql`, `mysqldump`, and `mysqlbinlog` versions.
- The command with secrets and private paths removed.
- Exit code and complete sanitized JSON error.
- Whether the issue reproduces with `--dry-run`.
- Relevant archive manifest fields without business-sensitive values.

Never include passwords, option-file contents, environment values, database contents, internal hostnames, or retained SQL. Replace them with explicit markers such as `<redacted-host>`.

## Recovery Help

For restore and PITR incidents, state whether the original database is still available, whether an isolated drill was performed, and whether the error reports a retained private SQL path. Do not alter or publish a retained SQL file while requesting support.
