# Development Guide

DumpGuard is a Go 1.22 project. Preserve shell-free execution, private credentials, immutable archives, and explicit confirmation for destructive operations.

## Repository layout

```text
cmd/dumpguard/       CLI and process exit behavior
internal/archive/    archive triplets, verification, listing, pruning
internal/backup/     database selection and backup orchestration
internal/config/     YAML and credential validation
internal/mysql/      official MySQL tool arguments
internal/pitr/       binlog preview and guarded apply
internal/restore/    verified restore and pre-backup protection
internal/runner/     shell-free execution and redaction
tests/integration/   Docker MySQL integration matrix
docs/                English and matching zh-CN documentation
```

Keep packages focused on these ownership boundaries and prefer standard-library or existing project APIs.

## Build and test targets

Install Go 1.22 and official MySQL client tools, then run:

```bash
make build
make test
make integration
make check-docs
make check-repo
make release VERSION=v0.1.0 COMMIT="$(git rev-parse HEAD)" BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
```

`make integration` requires Docker. Artifacts go to `bin/`; `make clean` removes them.

## Test-driven changes

Write a failing test before implementation, make the smallest behavioral change, then refactor while tests stay green. Cover success, invalid input, cancellation, cleanup, permissions, and retained files where relevant. Unit tests must not depend on network access, timing, or a local MySQL server.

```bash
go test ./internal/archive -count=1
go test -race ./... -count=1
go vet ./...
```

Race and vet failures block release. Do not weaken tests or security checks to pass CI.

## Integration matrix

Docker tests exercise real backup, verify, restore, and PITR flows against MySQL 5.7, 8.0, and 8.4:

```bash
MYSQL_VERSION=5.7 ./tests/integration/run.sh
MYSQL_VERSION=8.0 ./tests/integration/run.sh
MYSQL_VERSION=8.4 ./tests/integration/run.sh
```

Run all versions after changing SQL compatibility, client arguments, manifests, restore, PITR, credentials, filesystem behavior, or integration infrastructure. Never point integration configuration at production paths.

## Documentation checks

English and `docs/zh-CN/` pages are pairs. Keep heading depth and count aligned, and keep commands, flags, paths, configuration keys, JSON fields, and version literals identical.

```bash
make check-docs
```

The check rejects missing pages, heading-count mismatches, broken links, and legacy placeholders. Update both languages with every user-visible change.

## CI and release builds

GitHub Actions runs unit, race, vet, repository, macOS, and Docker matrix checks. GoReleaser uses `CGO_ENABLED=0` to build `dumpguard` for Linux and macOS on amd64 and arm64, inject metadata, create tarballs, and publish `checksums.txt`.

Official artifacts come only from clean tags matching `v*.*.*`. Inspect [.github/workflows](../.github/workflows) and [.goreleaser.yaml](../.goreleaser.yaml) before changing delivery.

## Contribution and security

Follow [CONTRIBUTING.md](../CONTRIBUTING.md) and the [Code of Conduct](../CODE_OF_CONDUCT.md). Keep commits scoped, add regression tests, update both languages, and describe operational and security impact.

Report vulnerabilities privately under [SECURITY.md](../SECURITY.md). Never commit credentials, production manifests, dumps, retained PITR SQL, customer data, or sensitive logs.

## Release process

1. Confirm the version, write the matching bilingual section in [CHANGELOG.md](../CHANGELOG.md), and run `make check-release-notes VERSION=v0.1.0`.
2. From a clean worktree, run `go test -race ./...`, `go vet ./...`, `make integration`, `make check-docs`, and `make check-repo`.
3. Verify Linux and macOS builds for amd64 and arm64 and inspect `dumpguard version`.
4. Merge reviewed changes to `main`, create an annotated semantic tag, and push it.
5. Monitor the [Release workflow](../.github/workflows/release.yml) until release-note extraction and GoReleaser succeed.
6. Verify release notes, four archives, `checksums.txt`, and downloaded checksums.
7. Record exceptions in [CHANGELOG.md](../CHANGELOG.md) and follow [SUPPORT.md](../SUPPORT.md).
