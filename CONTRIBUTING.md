# Contributing to DumpGuard

Thank you for helping improve reliable MySQL recovery. Contributions are accepted under Apache-2.0 and must follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## Before You Start

- Use an issue for significant behavior or compatibility changes before implementation.
- Never include production credentials, database contents, internal hostnames, or customer paths in code, fixtures, logs, or screenshots.
- Keep changes focused. Compatibility with MySQL 5.7, 8.0, and 8.4 is part of the public contract.
- Read the [development guide](docs/development.md), [configuration reference](docs/configuration.md), and [security policy](SECURITY.md).

## Development Setup

Requirements: Go 1.22 or newer, `rg`, Docker with Compose, and official MySQL client tools for manual testing.

```sh
git clone https://github.com/taotecode/dumpguard-mysql.git
cd dumpguard-mysql
go mod download
go test ./...
```

## Workflow

1. Create a focused branch from `main`.
2. Add a failing test or documentation check before changing behavior.
3. Implement the smallest coherent change.
4. Run focused tests, then the complete validation appropriate to the change.
5. Update English and Simplified Chinese documentation together when commands, configuration, workflows, or operational guarantees change.
6. Open a pull request with exact verification commands and results.

Use clear commits, preferably Conventional Commits such as `feat:`, `fix:`, `docs:`, `test:`, and `chore:`. Do not mix unrelated formatting or generated-file churn into a functional change.

## Required Verification

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test -race ./...
make check-docs
make check-repo
```

Run `make integration` for changes to MySQL arguments, archives, backup, restore, PITR, credentials, process execution, Docker fixtures, or release behavior. The integration matrix exercises MySQL 5.7, 8.0, and 8.4.

## Pull Requests

The pull request must explain:

- The operational problem and resulting behavior.
- Security and backward-compatibility impact.
- Tests added or changed.
- Exact local commands and CI evidence.
- Documentation updated in both languages.

Maintainers may request smaller commits, additional failure-path tests, or a recovery drill before merging.

## Reporting Security Issues

Do not open a public issue for a vulnerability. Follow [SECURITY.md](SECURITY.md) and use GitHub private vulnerability reporting.
