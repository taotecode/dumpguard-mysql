# Security Policy

## Supported Versions

Security fixes are provided for the latest released minor line. Before the first stable release, only the latest `0.1.x` release is supported.

## Report a Vulnerability

Do not disclose a vulnerability in a public issue, discussion, pull request, or log. Use [GitHub private vulnerability reporting](https://github.com/taotecode/dumpguard-mysql/security/advisories/new).

Include:

- Affected version and platform.
- Impact and realistic attack scenario.
- Minimal reproduction without real credentials or customer data.
- Whether archive, credential, retained SQL, path ownership, or process boundaries are involved.
- A proposed mitigation if available.

Maintainers will acknowledge a complete report within seven days, investigate privately, and coordinate disclosure after a fix or documented mitigation is available. Please allow reasonable time for supported-version tests across MySQL 5.7, 8.0, and 8.4.

## Security Boundaries

DumpGuard reduces accidental exposure and unsafe recovery, but operators remain responsible for host security, MySQL privileges, encryption at rest, backup transport, retention policy, and disaster-recovery access controls. Backup archives, manifests, credentials, logs, and retained PITR SQL may contain sensitive operational information.

Security-sensitive behavior includes:

- Credential precedence and private option-file validation.
- Operator-managed backup-root ownership and `0700` permissions; DumpGuard applies `0700` to archive subdirectories it creates.
- Exact `0600` credential and retained-SQL permissions.
- Archive identity, checksum, manifest, and no-replace publication.
- Symlink, path replacement, and time-of-check/time-of-use defenses.
- Child-process environment, cancellation, and output redaction.

See [Configuration](docs/configuration.md), [Backup and restore](docs/backup-and-restore.md), and [PITR](docs/pitr.md) for the operational requirements.
