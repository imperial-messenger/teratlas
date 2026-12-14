#!/usr/bin/env bash
# TerAtlas の配る物を作る台本。
#   scripts/build-release.sh [出力のフォルダー（既定 dist）]
# 作る物：Linux の amd64・arm64 と macOS の arm64 の実行ファイル（-trimpath・外の部品なし）と、sha256 の一覧（SHA256SUMS）。
# 出力のフォルダー（dist/）は .gitignore に入っていて、commit しない。ネットには出ない。
# 出力のフォルダーの中の、同じ名前の物は上書きする（フォルダーごと消すことはしない）。
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
out="${1:-$root/dist}"

targets=(
  "linux amd64"
  "linux arm64"
  "darwin arm64"
)

mkdir -p "$out"

names=()
for t in "${targets[@]}"; do
  read -r goos goarch <<<"$t"
  name="teratlas-${goos}-${goarch}"
  names+=("$name")
  echo "build $name"
  (
    cd "$root"
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" GOFLAGS="-mod=readonly" \
      go build -trimpath -ldflags "-s -w -buildid=" -o "$out/$name" ./cmd/teratlas
  )
done

# sha256 の一覧（どちらかの道具がある）。今作った物だけを並べる。
(
  cd "$out"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${names[@]}" >SHA256SUMS
  else
    shasum -a 256 "${names[@]}" >SHA256SUMS
  fi
)

echo "done: $out"
cat "$out/SHA256SUMS"
