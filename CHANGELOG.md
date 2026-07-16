# Changelog

This project follows [Semantic Versioning](https://semver.org/). Notable changes are documented here.

## [Unreleased]

## [0.1.0] - 2026-07-16

### Added

- Unified `dumpguard` CLI for configuration, backup, listing, verification, guarded restore, PITR preview/apply, and version output.
- Atomic gzip archive publication with SHA-256 checksum and versioned JSON manifest sidecars.
- MySQL 5.7, 8.0, and 8.4 end-to-end backup, restore, and PITR integration matrix.
- Stable text and JSON output with explicit exit codes and per-process timeouts.
- English and Simplified Chinese user, operations, troubleshooting, and development documentation.
- GitHub Actions CI and GoReleaser builds for Linux/macOS on amd64/arm64.

### Security

- Password-free argv, credential-source precedence, exact `0600` option-file checks, final-path symlink rejection, and temporary credential cleanup.
- Private `0700` archive subdirectories, no-replace archive publication, file-identity checks, and protected recovery snapshots.
- Explicit confirmation for destructive operations and SHA-256 binding for retained PITR SQL.
- Credential, environment, command, and error redaction across external process boundaries.

### Changed

- Replaced the legacy shell entrypoints and INI configuration with a Go 1.22 CLI and strict YAML configuration.

[Unreleased]: https://github.com/taotecode/dumpguard-mysql/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/taotecode/dumpguard-mysql/releases/tag/v0.1.0
