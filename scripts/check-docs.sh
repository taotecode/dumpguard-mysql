#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

required=(
  LICENSE NOTICE CONTRIBUTING.md CODE_OF_CONDUCT.md SECURITY.md SUPPORT.md
  CHANGELOG.md MIGRATION.md README.md README.zh-CN.md
)

pairs=(
  "README.md|README.zh-CN.md"
  "docs/getting-started.md|docs/zh-CN/getting-started.md"
  "docs/configuration.md|docs/zh-CN/configuration.md"
  "docs/commands.md|docs/zh-CN/commands.md"
  "docs/backup-and-restore.md|docs/zh-CN/backup-and-restore.md"
  "docs/pitr.md|docs/zh-CN/pitr.md"
  "docs/troubleshooting.md|docs/zh-CN/troubleshooting.md"
  "docs/development.md|docs/zh-CN/development.md"
)

for file in "${required[@]}"; do
  [[ -s "$file" ]] || { echo "missing documentation: $file" >&2; exit 1; }
done

for pair in "${pairs[@]}"; do
  english="${pair%%|*}"
  chinese="${pair#*|}"
  [[ -s "$english" ]] || { echo "missing documentation: $english" >&2; exit 1; }
  [[ -s "$chinese" ]] || { echo "missing documentation: $chinese" >&2; exit 1; }

  english_headings="$(rg -c '^#{2,3} ' "$english" || true)"
  chinese_headings="$(rg -c '^#{2,3} ' "$chinese" || true)"
  if [[ "$english_headings" != "$chinese_headings" ]]; then
    echo "heading count mismatch: $english ($english_headings), $chinese ($chinese_headings)" >&2
    exit 1
  fi
done

while IFS= read -r file; do
  markdown_links=""
  if markdown_links="$(rg -o '\[[^]]+\]\([^)]+\)' "$file")"; then
    :
  else
    status=$?
    if [[ "$status" -ne 1 ]]; then
      echo "failed to scan Markdown links in $file" >&2
      exit "$status"
    fi
  fi

  while IFS= read -r markdown_link; do
    [[ -z "$markdown_link" ]] && continue
    target="${markdown_link#*(}"
    target="${target%)}"
    target="${target%%#*}"
    [[ -z "$target" || "$target" == http://* || "$target" == https://* || "$target" == mailto:* ]] && continue
    target="${target%% \"*}"
    resolved="$(dirname "$file")/$target"
    [[ -e "$resolved" ]] || { echo "broken relative link in $file: $target" >&2; exit 1; }
  done <<< "$markdown_links"
done < <(find . -path './.git' -prune -o -path './docs/superpowers' -prune -o -name '*.md' -type f -print | sort)

if rg -n 'yourusername|your_password|config\.ini|fully tested in Docker' README.md README.zh-CN.md; then
  echo "README contains a forbidden placeholder or legacy instruction" >&2
  exit 1
fi

echo "documentation checks passed"
