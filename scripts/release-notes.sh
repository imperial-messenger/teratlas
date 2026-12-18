#!/usr/bin/env bash
# CHANGELOG.md から、ある版の項（英語・日本語）を取り出して、リリースの説明文にする。
#   scripts/release-notes.sh v0.1.0
# 項は "## v0.1.0" の行の次から、次の見出し（"# " か "## "）か区切り（"---"）の手前まで。
# 項が無いときは、何も出さずに失敗する。
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

awk -v version="${1:?版の名前を渡してください}" '
  /^## / || /^# / || /^---$/ {
    on = ($1 == "##" && $2 == version)
    if (on) { if (found) printf "---\n"; found = 1 }
    next
  }
  on { print }
  END { if (!found) exit 1 }
' "$root/CHANGELOG.md"
