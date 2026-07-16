#!/usr/bin/env bash
set -Eeuo pipefail

tag="${1:-}"
changelog="${2:-CHANGELOG.md}"

if [[ ! "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "release tag must match vMAJOR.MINOR.PATCH: $tag" >&2
  exit 2
fi
[[ -f "$changelog" ]] || { echo "changelog not found: $changelog" >&2; exit 2; }

version="${tag#v}"
notes="$({
  awk -v version="$version" '
    BEGIN { heading = "## [" version "]" }
    index($0, heading) == 1 && (length($0) == length(heading) || substr($0, length(heading) + 1, 1) == " ") {
      found = 1
      next
    }
    found && ($0 ~ /^## \[/ || $0 ~ /^\[[^]]+\]:/) { exit }
    found { lines[++count] = $0 }
    END {
      if (!found) exit 3
      first = 1
      while (first <= count && lines[first] == "") first++
      last = count
      while (last >= first && lines[last] == "") last--
      for (i = first; i <= last; i++) print lines[i]
    }
  ' "$changelog"
} || status=$?; [[ "${status:-0}" -eq 0 ]] || {
  echo "release notes not found for $tag in $changelog" >&2
  exit 2
})"

[[ -n "$notes" ]] || { echo "release notes are empty for $tag" >&2; exit 2; }
if grep -Eiq '(^|[^[:alnum:]_])(TODO|TBD)([^[:alnum:]_]|$)|待定|占位' <<< "$notes"; then
  echo "release notes contain a placeholder for $tag" >&2
  exit 2
fi

printf '%s\n' "$notes"
