# Documentation and v0.1.0 Release Design

## Objective

Publish DumpGuard for MySQL v0.1.0 with a polished GitHub entry page, aligned English and Simplified Chinese documentation, complete user and contributor references, and a verified automated release pipeline.

## Documentation Architecture

The repository README files remain concise entry pages. Detailed material lives under `docs/`:

| English | Simplified Chinese | Purpose |
| --- | --- | --- |
| `docs/getting-started.md` | `docs/zh-CN/getting-started.md` | Installation, prerequisites, first backup, verification, and restore drill |
| `docs/configuration.md` | `docs/zh-CN/configuration.md` | Complete YAML and credential reference |
| `docs/commands.md` | `docs/zh-CN/commands.md` | CLI commands, flags, output, and exit codes |
| `docs/backup-and-restore.md` | `docs/zh-CN/backup-and-restore.md` | Archive lifecycle and guarded restore operations |
| `docs/pitr.md` | `docs/zh-CN/pitr.md` | Point-in-time recovery prerequisites and runbook |
| `docs/troubleshooting.md` | `docs/zh-CN/troubleshooting.md` | Diagnoses based on stable error messages |
| `docs/development.md` | `docs/zh-CN/development.md` | Local setup, tests, repository checks, and contribution workflow |

The existing governance documents remain canonical and are linked from both README files. `MIGRATION.md` remains the canonical legacy-shell migration guide.

## Bilingual Alignment Contract

`README.md` and `README.zh-CN.md` use the same section order, tables, commands, links, warnings, compatibility statements, and release-installation paths. Each detailed English guide has one Chinese counterpart with the same headings and code blocks. Product names, CLI flags, file paths, JSON fields, error text, and security requirements are not translated or altered.

A repository check validates the paired file list, heading counts, and relative links. This prevents one language from silently falling behind.

## README Presentation

The README header contains the product name, literal value proposition, language switch, release/CI/license/Go badges, and a compact navigation row. The body uses:

1. A short operational overview.
2. A feature table focused on verifiable archives, guarded restore, PITR, credential safety, and stable JSON.
3. A compact workflow diagram rendered with Mermaid.
4. Compatibility and prerequisites.
5. A release-first quick start, followed by source installation.
6. A minimal end-to-end command example.
7. A documentation index and project governance links.
8. Recovery warnings, trademark notice, and license.

No decorative hero image is required. Badges, tables, a workflow diagram, and disciplined spacing provide visual hierarchy without adding binary branding assets that would need separate maintenance.

## Release Design

The release version is `v0.1.0`. Before tagging:

- All local unit, race, vet, documentation, repository, and integration checks pass.
- English and Chinese documentation checks pass.
- `CHANGELOG.md` contains a dated `0.1.0` section.
- The working tree is clean and `main` is synchronized with GitHub.

Pushing the annotated `v0.1.0` tag triggers the existing GoReleaser workflow. It builds Linux and macOS archives for amd64 and arm64, injects version metadata, publishes SHA-256 checksums, and creates a GitHub Release with generated notes. Completion requires rereading the GitHub workflow result and release asset list, then downloading at least one archive and verifying its checksum and embedded `dumpguard version` output.

## Failure Handling

Documentation commands must match the actual Cobra help output. Relative links are checked locally. A failed release workflow does not justify moving or recreating the tag; fix the workflow on `main`, delete the failed GitHub release/tag only when necessary, recreate the tag on the corrected commit, and verify assets again.
