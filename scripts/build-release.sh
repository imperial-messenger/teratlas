#!/usr/bin/env bash
# TerAtlas の配る物を作る台本。
#   scripts/build-release.sh [出力のフォルダー（既定 dist）]
# 作る物：Linux の amd64・arm64 と macOS の arm64 の実行ファイル（-trimpath・外の部品なし）と、sha256 の一覧（SHA256SUMS）。
# 環境変数：
#   TARGETS  作る先を "OS/CPU" の空白区切りで選ぶ（例："linux/amd64 linux/arm64"。無ければ上の3つ）。
#   VERSION  埋め込む版（例：v0.1.0。無ければ埋め込まない）。
# 出力のフォルダー（dist/）は .gitignore に入っていて、commit しない。ネットには出ない。
# 出力のフォルダーの中の、同じ名前の物は上書きする（フォルダーごと消すことはしない）。
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
out="${1:-$root/dist}"

read -r -a targets <<<"${TARGETS:-linux/amd64 linux/arm64 darwin/arm64}"

ldflags="-s -w -buildid="
version="${VERSION:-}"
if [ -n "$version" ]; then
  if [[ ! "$version" =~ ^v[0-9A-Za-z.+-]+$ ]]; then
    echo "VERSION の形が違う（v で始まる版の名前）" >&2
    exit 2
  fi
  ldflags="$ldflags -X main.version=$version"
fi

mkdir -p "$out"

names=()
for t in "${targets[@]}"; do
  goos="${t%%/*}"
  goarch="${t#*/}"
  name="teratlas-${goos}-${goarch}"
  names+=("$name")
  echo "build $name"
  (
    cd "$root"
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" GOFLAGS="-mod=readonly" \
      go build -trimpath -ldflags "$ldflags" -o "$out/$name" ./cmd/teratlas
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
