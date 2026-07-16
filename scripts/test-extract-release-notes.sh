#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$ROOT_DIR/scripts/extract-release-notes.sh"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

cat > "$TMP_DIR/CHANGELOG.md" <<'EOF'
# Changelog

## [Unreleased]

## [0.2.0] - 2026-08-01

### 中文

- 新增恢复预检。

### English

- Added restore preflight checks.

## [0.1.0] - 2026-07-16

- Older release.

[0.2.0]: https://example.test/v0.2.0
EOF

expected=$'### 中文\n\n- 新增恢复预检。\n\n### English\n\n- Added restore preflight checks.'
actual="$("$SCRIPT" v0.2.0 "$TMP_DIR/CHANGELOG.md")"
[[ "$actual" == "$expected" ]] || {
  printf 'unexpected release notes:\n%s\n' "$actual" >&2
  exit 1
}

if "$SCRIPT" v9.9.9 "$TMP_DIR/CHANGELOG.md" >/dev/null 2>&1; then
  echo "missing release version unexpectedly succeeded" >&2
  exit 1
fi

sed 's/Added restore preflight checks/TODO/' "$TMP_DIR/CHANGELOG.md" > "$TMP_DIR/CHANGELOG-placeholder.md"
if "$SCRIPT" v0.2.0 "$TMP_DIR/CHANGELOG-placeholder.md" >/dev/null 2>&1; then
  echo "placeholder release notes unexpectedly succeeded" >&2
  exit 1
fi

echo "release notes extraction tests passed"
